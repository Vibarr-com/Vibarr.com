package iptv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestNonMediaTextTypeRejectedOnPartialContent(t *testing.T) {
	for _, ct := range []string{
		"application/json",
		"application/json; charset=utf-8",
		"text/html",
		"application/xml",
		"application/problem+json",
	} {
		t.Run(ct, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", ct)
				w.Header().Set("Content-Range", "bytes 0-15/16")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write([]byte(`{"secret":"ok"}!`))
			}))
			defer up.Close()

			dir := t.TempDir()
			dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = dbm.Close() })

			svc := NewService(dbm, dir)
			req := httptest.NewRequest(http.MethodGet, "/stream?remux=0", nil)
			req.Header.Set("Range", "bytes=0-15")
			rec := httptest.NewRecorder()
			svc.ServeStream(rec, req, StreamTarget{ID: 1, URL: up.URL + "/live.mp4"})
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("206 with %s returned %d (%q), want 502", ct, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestPublicPlaylistSkipsPrivateChannelURLs(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	m3u := "#EXTM3U\n" +
		"#EXTINF:-1,Local Admin\nhttp://127.0.0.1:9705/api/v1/settings\n" +
		"#EXTINF:-1,LAN Router\nhttp://192.168.1.1/status\n" +
		"#EXTINF:-1,Public Stream\nhttps://203.0.113.50/live/stream.m3u8\n"

	svc := NewService(dbm, dir)
	// Override the playlist HTTP client to serve our synthetic M3U for a public playlist URL.
	svc.fetchClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "audio/x-mpegurl")
			_, _ = rec.WriteString(m3u)
			return rec.Result(), nil
		}),
	}

	ctx := context.Background()
	src, err := svc.CreatePlaylist(ctx, SourceInput{
		Name: "Public Provider",
		URL:  "https://203.0.113.10/playlist.m3u",
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.SyncPlaylist(ctx, src.ID)
	if err != nil {
		t.Fatalf("SyncPlaylist: %v", err)
	}
	if res.Skipped != 2 {
		t.Fatalf("expected 2 private channel URLs skipped from public playlist, got skipped=%d added=%d", res.Skipped, res.Added)
	}
	if res.Added != 1 {
		t.Fatalf("expected 1 public channel added, got %d", res.Added)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

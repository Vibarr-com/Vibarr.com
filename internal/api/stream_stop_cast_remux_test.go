package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

const stopTestFilmSize = 64 << 20

// newStreamStopServer serves one large film and swaps ffmpeg for a program that never stops writing.
func newStreamStopServer(t *testing.T) (*Server, *httptest.Server, *auth.User) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script standing in for ffmpeg")
	}
	dir := t.TempDir()
	filmDir := filepath.Join(dir, "media", "Movies", "Film")
	if err := os.MkdirAll(filmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	film, err := os.Create(filepath.Join(filmDir, "Film.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if err := film.Truncate(stopTestFilmSize); err != nil {
		t.Fatal(err)
	}
	_ = film.Close()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "ffmpeg"), []byte("#!/bin/sh\nexec yes 0123456789abcdef\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")

	cfg, err := config.Load("127.0.0.1", 0, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	rawMedia, _ := json.Marshal(filepath.Join(dir, "media"))
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`,
			string(rawMedia), time.Now().UTC().Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, owner
}

// bytesAfterStop starts playing, ends the person's streams, and reports how much arrived before
// the response ended. ok is false when the response was still running after the wait.
func bytesAfterStop(t *testing.T, srv *Server, userID int64, req *http.Request) (n int64, ok bool) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("play = %d %s", resp.StatusCode, raw)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 1)); err != nil {
		t.Fatalf("first byte: %v", err)
	}
	srv.stopUserWatchStreams(userID)
	done := make(chan int64, 1)
	go func() {
		rest, _ := io.Copy(io.Discard, resp.Body)
		done <- rest + 1
	}()
	select {
	case n = <-done:
		return n, true
	case <-time.After(10 * time.Second):
		return 0, false
	}
}

func castLink(t *testing.T, srv *Server, ts *httptest.Server, owner *auth.User, remux bool) *http.Request {
	t.Helper()
	srv.setAuthMode("proxy_auth")
	tok, err := srv.signCastToken(context.Background(), castTokenClaims{
		UserID: owner.ID, Role: "owner", Method: "proxy", Path: "Movies/Film/Film.mp4", Remux: remux,
		Exp: time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/player/cast/stream?ct="+tok, nil)
	return req
}

func TestStoppingAPersonEndsTheirCastStream(t *testing.T) {
	srv, ts, owner := newStreamStopServer(t)
	n, ok := bytesAfterStop(t, srv, owner.ID, castLink(t, srv, ts, owner, false))
	if !ok || n >= stopTestFilmSize {
		t.Fatalf("the cast stream ran to the end of the film (%d bytes, ended=%v)", n, ok)
	}
	tr := srv.watchTracker()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if len(tr.streams) != 0 {
		t.Fatal("the ended cast stream is still listed as playing")
	}
}

func TestStoppingAPersonEndsTheirCastRemux(t *testing.T) {
	srv, ts, owner := newStreamStopServer(t)
	if _, ok := bytesAfterStop(t, srv, owner.ID, castLink(t, srv, ts, owner, true)); !ok {
		t.Fatal("the cast remux kept sending after the person's streams were stopped")
	}
}

func TestStoppingAPersonEndsTheirDeviceRemux(t *testing.T) {
	srv, ts, owner := newStreamStopServer(t)
	var cookie *http.Cookie
	post := func(path string, body, out any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		got, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 300 {
			t.Fatalf("POST %s = %d %s", path, resp.StatusCode, got)
		}
		for _, c := range resp.Cookies() {
			if c.Name == "vibarr_session" {
				cookie = c
			}
		}
		if out != nil {
			if err := json.Unmarshal(got, out); err != nil {
				t.Fatalf("POST %s: %v", path, err)
			}
		}
	}
	post("/api/v1/auth/login", map[string]any{"username": "owner", "password": "StrongPass123!"}, nil)
	var qr struct {
		Payload string `json:"payload"`
	}
	post("/api/v1/connect/qr", map[string]any{"server_url": ts.URL}, &qr)
	var paired struct {
		DeviceToken string `json:"device_token"`
	}
	post("/api/v1/connect/v1/redeem", map[string]any{"code": qr.Payload, "device_name": "Phone", "platform": "ios", "app_version": "1.0"}, &paired)

	get := func(path string) *http.Request {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+paired.DeviceToken)
		return req
	}
	resp, err := http.DefaultClient.Do(get("/api/v1/watch/v1/catalog"))
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Items []struct {
			ItemID string `json:"item_id"`
		} `json:"items"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&cat)
	resp.Body.Close()
	if len(cat.Items) != 1 {
		t.Fatalf("catalog = %d items, want the one film", len(cat.Items))
	}
	if _, ok := bytesAfterStop(t, srv, owner.ID, get("/api/v1/watch/v1/remux?item="+cat.Items[0].ItemID)); !ok {
		t.Fatal("the device remux kept sending after the person's streams were stopped")
	}
}

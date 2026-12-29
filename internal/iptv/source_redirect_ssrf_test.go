package iptv

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestOpenSourcePublicBlocksPrivateRedirect(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	privateHit := false
	privateSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		privateHit = true
		_, _ = w.Write([]byte("#EXTM3U\n"))
	}))
	defer privateSrv.Close()

	svc := NewService(dbm, dir)
	// Intercept the initial public fetch and answer with a 302 into our loopback server while
	// keeping svc.fetchClient's real CheckRedirect function intact.
	origCheckRedirect := svc.fetchClient.CheckRedirect
	svc.fetchClient = &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: origCheckRedirect,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Hostname() == "1.1.1.1" {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": []string{privateSrv.URL + "/internal.m3u"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    req,
				}, nil
			}
			return http.DefaultTransport.RoundTrip(req)
		}),
	}

	rc, _, err := svc.openSource(context.Background(), playlistKind, sourceRow{
		ID:         1,
		SourceType: "url",
		URL:        "https://1.1.1.1/public.m3u",
	}, nil)
	if err == nil {
		_ = rc.Close()
		t.Fatal("expected public playlist refresh redirecting to loopback to be blocked")
	}
	if privateHit {
		t.Fatal("private target was contacted via public playlist refresh redirect")
	}
}

func TestViewerSlotsAcquireChannelLimitsSimultaneousChannels(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	v := NewViewerSlots()
	v.Now = func() time.Time { return now }

	// Active slot on ch:1 blocks a simultaneous second channel ch:2 when max=1.
	rel1, ok := v.AcquireChannel("u:1", "ch:1", 1)
	if !ok {
		t.Fatal("expected first channel acquisition to succeed")
	}
	if _, ok := v.AcquireChannel("u:1", "ch:2", 1); ok {
		t.Fatal("expected simultaneous different channel for same viewer to be denied under max=1")
	}
	// Concurrent request for the SAME channel (e.g. HLS segment + playlist) reuses the slot.
	rel1b, ok := v.AcquireChannel("u:1", "ch:1", 1)
	if !ok {
		t.Fatal("expected same-channel concurrent request to share slot")
	}
	rel1b(false)

	// Once ch:1 releases with linger, switching to ch:2 reuses the lingering slot.
	rel1(true)
	rel2, ok := v.AcquireChannel("u:1", "ch:2", 1)
	if !ok {
		t.Fatal("expected channel switch from lingering slot to succeed under max=1")
	}
	// With max=2, the same viewer can open two simultaneous channels, but not three.
	rel3, ok := v.AcquireChannel("u:1", "ch:3", 2)
	if !ok {
		t.Fatal("expected second simultaneous channel under max=2 to succeed")
	}
	if _, ok := v.AcquireChannel("u:1", "ch:4", 2); ok {
		t.Fatal("expected third simultaneous channel under max=2 to be denied")
	}
	rel2(false)
	rel3(false)
	if got := v.InUse(); got != 0 {
		t.Fatalf("expected 0 slots in use after non-lingering release, got %d", got)
	}
}

func TestExportCleanedXMLTVFiltersToExportedChannelsBeforeLimit(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	ctx := context.Background()
	svc := NewService(dbm, dir)
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "Test", URL: "http://127.0.0.1/pl.m3u"})
	if err != nil {
		t.Fatal(err)
	}
	nowStr := time.Now().UTC().Format(tsFormat)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO iptv_channels (playlist_id, name, tvg_id, stream_url, enabled, missing_since, updated_at)
			 VALUES (?, 'Zulu News', 'zzz.news', 'http://127.0.0.1/z.ts', 1, '', ?)`,
			pl.ID, nowStr)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	epgStart := time.Now().UTC().Add(-10 * time.Minute).Format(tsFormat)
	epgEnd := time.Now().UTC().Add(50 * time.Minute).Format(tsFormat)
	if err := dbm.WriteCache(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx,
			`INSERT INTO iptv_epg_programs (source_id, channel_tvg_id, title, start_utc, end_utc) VALUES (1, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		// Insert >10000 programmes for an unexported channel alphabetically before zzz.news.
		for i := 0; i < 10050; i++ {
			if _, err := stmt.ExecContext(ctx, "aaa.unexported", "Noise", epgStart, epgEnd); err != nil {
				return err
			}
		}
		_, err = stmt.ExecContext(ctx, "zzz.news", "Target Show", epgStart, epgEnd)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	raw, err := svc.ExportCleanedXMLTV(ctx)
	if err != nil {
		t.Fatalf("ExportCleanedXMLTV: %v", err)
	}
	if !strings.Contains(string(raw), "Target Show") {
		t.Fatalf("expected ExportCleanedXMLTV to include exported channel programme even after >10000 unexported rows; got %s", string(raw))
	}
}

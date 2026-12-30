package indexers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestIndexerRetriesTransientConnectionReset(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			// Abruptly close TCP socket without writing a response (simulates stale keep-alive / HTTP/2 reset).
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
		}
		if r.URL.Query().Get("t") == "caps" {
			_, _ = io.WriteString(w, `<?xml version="1.0"?><caps><server title="TestIdx"/><searching><search available="yes"/></searching></caps>`)
			return
		}
		_, _ = io.WriteString(w, `<?xml version="1.0"?><rss version="2.0"><channel><item><title>Dune.2024.1080p.WEB-DL-GRP</title><link>https://example.invalid/nzb/1</link><enclosure url="https://example.invalid/nzb/1" length="1073741824" type="application/x-nzb"/></item></channel></rss>`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := NewService(dbm, nil)

	ctx := context.Background()
	res, err := svc.TestFeed(ctx, "newznab", srv.URL, "key123")
	if err != nil || !res.OK {
		t.Fatalf("TestFeed should succeed after single reset retry, got res=%+v err=%v", res, err)
	}
	if attempts.Load() != 3 {
		t.Fatalf("expected 3 requests (1 reset + 1 retry + the key check), got %d", attempts.Load())
	}

	// Now test queryOne retry too
	attempts.Store(0)
	ix, err := svc.Add(ctx, AddIndexerInput{Name: "FlakyProxy", Protocol: "newznab", BaseURL: srv.URL, APIKey: "key123"})
	if err != nil {
		t.Fatal(err)
	}
	items, _, err := svc.SearchAll(ctx, "Dune 2024", "1080p-direct")
	if err != nil || len(items) != 1 {
		t.Fatalf("SearchAll should recover from reset, got items=%d err=%v", len(items), err)
	}
	updated, _, err := svc.getWithKey(ctx, ix.ID)
	if err != nil || updated.ConsecutiveFailures != 0 || updated.HealthStatus != "healthy" {
		t.Fatalf("healthy indexer must not be penalized after reset recovery: %+v", updated)
	}
}

func TestStructuredTMDBUnsupportedErrorDoesNotPenalizeIndexer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fn := r.URL.Query().Get("t")
		if fn == "movie" || fn == "tvsearch" {
			_, _ = io.WriteString(w, `<?xml version="1.0"?><error code="201" description="Incorrect parameter (tmdbid unsupported)"/>`)
			return
		}
		_, _ = io.WriteString(w, `<?xml version="1.0"?><rss version="2.0"><channel></channel></rss>`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := NewService(dbm, nil)

	ctx := context.Background()
	ix, err := svc.Add(ctx, AddIndexerInput{Name: "TextOnlyTracker", Protocol: "torznab", BaseURL: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}

	// Both movie and tvsearch unsupported 201 responses must return 0 results without marking indexer degraded!
	if items, _, err := svc.SearchMovieByTMDB(ctx, 438631, "1080p-direct"); err != nil || len(items) != 0 {
		t.Fatalf("SearchMovieByTMDB: items=%d err=%v", len(items), err)
	}
	if items, _, err := svc.SearchTVByTMDB(ctx, 95396, 1, 1, "1080p-direct"); err != nil || len(items) != 0 {
		t.Fatalf("SearchTVByTMDB: items=%d err=%v", len(items), err)
	}

	updated, _, err := svc.getWithKey(ctx, ix.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.ConsecutiveFailures != 0 || updated.HealthStatus != "healthy" {
		t.Fatalf("unsupported tmdbid must keep indexer healthy, got status=%q fails=%d err=%q",
			updated.HealthStatus, updated.ConsecutiveFailures, updated.LastError)
	}
}

package metadata

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestTMDBCacheSurvivesRestartAndInvalidatesOnKeyChange(t *testing.T) {
	var upstreamCalls atomic.Int32
	mockHTTP := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			upstreamCalls.Add(1)
			var body string
			status := http.StatusOK
			switch {
			case strings.Contains(r.URL.Path, "/movie/popular"):
				body = `{"page":1,"total_pages":2,"results":[{"id":777,"title":"Persisted Film","release_date":"2026-01-01","vote_average":8.4,"poster_path":"/p.jpg"}]}`
			case strings.Contains(r.URL.Path, "/tv/888/season/1"):
				body = `{"season_number":1,"name":"Season 1","episodes":[{"season_number":1,"episode_number":1,"name":"Pilot","air_date":"2026-02-01"}]}`
			case strings.Contains(r.URL.Path, "/tv/888"):
				body = `{"id":888,"name":"Persisted Series","first_air_date":"2026-02-01","seasons":[{"season_number":1,"episode_count":1,"name":"Season 1"}]}`
			default:
				status = http.StatusNotFound
				body = `{}`
			}
			return &http.Response{
				StatusCode: status,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	}

	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	ctx := context.Background()

	// Session 1: populate Discover, TVDetails, and TVSeason caches.
	db1, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("db.Open #1: %v", err)
	}
	c1 := NewClient(db1, nil)
	c1.http = mockHTTP
	hits1, hasMore1, err := c1.PopularMoviesPage(ctx, 1)
	if err != nil || len(hits1) != 1 || !hasMore1 || hits1[0].Title != "Persisted Film" {
		t.Fatalf("PopularMoviesPage #1 = %+v hasMore=%v err=%v", hits1, hasMore1, err)
	}
	tv1, err := c1.TVDetails(ctx, 888)
	if err != nil || tv1.Name != "Persisted Series" {
		t.Fatalf("TVDetails #1 = %+v err=%v", tv1, err)
	}
	se1, err := c1.TVSeason(ctx, 888, 1)
	if err != nil || len(se1.Episodes) != 1 {
		t.Fatalf("TVSeason #1 = %+v err=%v", se1, err)
	}
	if err := db1.Close(); err != nil {
		t.Fatalf("db.Close #1: %v", err)
	}
	if got := upstreamCalls.Load(); got != 3 {
		t.Fatalf("upstream calls after warm-up = %d, want 3", got)
	}

	// Session 2 (simulated container restart): brand-new Client + reopened DBs must hit cache.db with 0 HTTP calls.
	db2, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("db.Open #2: %v", err)
	}
	defer db2.Close()
	c2 := NewClient(db2, nil)
	c2.http = mockHTTP
	hits2, hasMore2, err := c2.PopularMoviesPage(ctx, 1)
	if err != nil || len(hits2) != 1 || !hasMore2 || hits2[0].Title != "Persisted Film" {
		t.Fatalf("PopularMoviesPage #2 = %+v hasMore=%v err=%v", hits2, hasMore2, err)
	}
	tv2, err := c2.TVDetails(ctx, 888)
	if err != nil || tv2.Name != "Persisted Series" {
		t.Fatalf("TVDetails #2 = %+v err=%v", tv2, err)
	}
	se2, err := c2.TVSeason(ctx, 888, 1)
	if err != nil || len(se2.Episodes) != 1 {
		t.Fatalf("TVSeason #2 = %+v err=%v", se2, err)
	}
	if got := upstreamCalls.Load(); got != 3 {
		t.Fatalf("upstream calls after restart = %d, want 3 (served from cache.db)", got)
	}

	// Changing TMDB API key must clear persistent cache so fresh calls hit upstream.
	if err := c2.SetTMDBKey(ctx, "new-custom-tmdb-api-key-12345"); err != nil {
		t.Fatalf("SetTMDBKey: %v", err)
	}
	if _, _, err := c2.PopularMoviesPage(ctx, 1); err != nil {
		t.Fatalf("PopularMoviesPage after key change: %v", err)
	}
	if got := upstreamCalls.Load(); got != 4 {
		t.Fatalf("upstream calls after SetTMDBKey = %d, want 4", got)
	}
}

package metadata

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestRecommendationsTMDB429NotNegativeCached(t *testing.T) {
	calls := 0
	c := NewClient(nil, nil)
	c.http = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"status_message":"rate limited"}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"page":1,"total_pages":1,"results":[{"id":777,"title":"Recovered Pick","release_date":"2025-05-01","vote_average":8.2,"poster_path":"/ok.jpg"}]}`)),
			}, nil
		}),
	}

	ctx := context.Background()
	if _, err := c.RecommendationsFor(ctx, "movie", 550); !errors.Is(err, ErrTMDBRateLimited) {
		t.Fatalf("expected ErrTMDBRateLimited on first call, got %v", err)
	}

	hits, err := c.RecommendationsFor(ctx, "movie", 550)
	if err != nil {
		t.Fatalf("expected second call to retry upstream after 429, got err=%v", err)
	}
	if calls != 2 || len(hits) != 1 || hits[0].TMDBID != 777 {
		t.Fatalf("expected 2 upstream calls and 1 hit, got calls=%d hits=%+v", calls, hits)
	}
}

func TestDiscoverPageWithNoPostersStillReportsHasMore(t *testing.T) {
	c := NewClient(nil, nil)
	c.http = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := `{"page":1,"total_pages":5,"results":[{"id":11,"title":"No Poster One","release_date":"2025-01-01","vote_average":7.0,"poster_path":""}]}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	}

	hits, hasMore, err := c.DiscoverMoviesPage(context.Background(), DiscoverFilter{Page: 1, Sort: "popular"})
	if err != nil {
		t.Fatalf("DiscoverMoviesPage error: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("expected 0 hits after poster filter, got %d", len(hits))
	}
	if !hasMore {
		t.Fatal("expected hasMore=true when total_pages > page even if page results had no posters")
	}
}

func TestResetCachesClearsSQLiteEvenIfCallerContextCancelled(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	c := NewClient(dbm, nil)
	c.putSearchCache(context.Background(), "en-US:__test__", []MovieSearchHit{{TMDBID: 42, Title: "Cached"}}, false, time.Hour)

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	c.ResetCaches(cancelledCtx)

	var count int
	if err := dbm.Cache.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM tmdb_cache").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expected tmdb_cache cleared even with cancelled caller ctx, got %d rows", count)
	}
}

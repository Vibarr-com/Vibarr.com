package metadata

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDiscoverPaginationFetchesAndCachesPages(t *testing.T) {
	calls := map[string]int{}
	c := NewClient(nil, nil)
	c.http = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			page := r.URL.Query().Get("page")
			key := r.URL.Path + "?page=" + page
			calls[key]++
			var body string
			switch page {
			case "1":
				body = `{"page":1,"total_pages":3,"results":[{"id":101,"title":"Page One Film","release_date":"2025-01-01","vote_average":8.1,"poster_path":"/p1.jpg"}]}`
			case "2":
				body = `{"page":2,"total_pages":3,"results":[{"id":202,"title":"Page Two Film","release_date":"2025-02-01","vote_average":7.9,"poster_path":"/p2.jpg"}]}`
			case "3":
				body = `{"page":3,"total_pages":3,"results":[{"id":303,"title":"Page Three Film","release_date":"2025-03-01","vote_average":7.5,"poster_path":"/p3.jpg"}]}`
			default:
				body = fmt.Sprintf(`{"page":%s,"total_pages":3,"results":[]}`, page)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	}

	ctx := context.Background()
	p1, more1, err := c.PopularMoviesPage(ctx, 1)
	if err != nil || len(p1) != 1 || p1[0].TMDBID != 101 || !more1 {
		t.Fatalf("page 1 = (%+v, more=%v, err=%v), want id=101 more=true", p1, more1, err)
	}
	p2, more2, err := c.PopularMoviesPage(ctx, 2)
	if err != nil || len(p2) != 1 || p2[0].TMDBID != 202 || !more2 {
		t.Fatalf("page 2 = (%+v, more=%v, err=%v), want id=202 more=true", p2, more2, err)
	}
	p3, more3, err := c.PopularMoviesPage(ctx, 3)
	if err != nil || len(p3) != 1 || p3[0].TMDBID != 303 || more3 {
		t.Fatalf("page 3 = (%+v, more=%v, err=%v), want id=303 more=false", p3, more3, err)
	}
	// Re-fetching page 2 must hit cache rather than calling TMDB again.
	p2Again, more2Again, err := c.PopularMoviesPage(ctx, 2)
	if err != nil || len(p2Again) != 1 || p2Again[0].TMDBID != 202 || !more2Again {
		t.Fatalf("cached page 2 = (%+v, more=%v, err=%v)", p2Again, more2Again, err)
	}
	if calls["/3/movie/popular?page=2"] != 1 {
		t.Fatalf("expected page 2 cached (1 upstream call), got %d", calls["/3/movie/popular?page=2"])
	}
	// Clamping out-of-range pages.
	if got := ClampDiscoverPage(0); got != 1 {
		t.Fatalf("ClampDiscoverPage(0) = %d, want 1", got)
	}
	if got := ClampDiscoverPage(999); got != MaxDiscoverPage {
		t.Fatalf("ClampDiscoverPage(999) = %d, want %d", got, MaxDiscoverPage)
	}
}

func TestDiscoverFilterBuildsExpectedTMDBQueryAndSmartHuntRotates(t *testing.T) {
	var seenPaths []string
	c := NewClient(nil, nil)
	c.http = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenPaths = append(seenPaths, r.URL.Path+"?"+r.URL.RawQuery)
			body := `{"page":1,"total_pages":5,"results":[{"id":555,"title":"Filtered Hit","name":"Filtered Hit","media_type":"movie","release_date":"2015-05-01","vote_average":8.2,"poster_path":"/f.jpg"}]}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	}

	ctx := context.Background()
	hits, more, err := c.DiscoverMoviesPage(ctx, DiscoverFilter{
		Page:      2,
		Sort:      "hidden_gems",
		Genre:     "scifi",
		MinRating: 7.5,
		Era:       "2010s",
	})
	if err != nil || len(hits) != 1 || !more {
		t.Fatalf("DiscoverMoviesPage filtered = (%+v, more=%v, err=%v)", hits, more, err)
	}
	if len(seenPaths) != 1 {
		t.Fatalf("expected 1 TMDB call, got %d", len(seenPaths))
	}
	got := seenPaths[0]
	for _, want := range []string{"/3/discover/movie?", "page=2", "with_genres=878", "vote_average.gte=7.5", "vote_count.lte=1500", "primary_release_date.gte=2010-01-01", "primary_release_date.lte=2019-12-31"} {
		if !strings.Contains(got, want) {
			t.Errorf("TMDB query %q missing %q", got, want)
		}
	}

	seenPaths = nil
	if _, err := c.SmartHuntVariant(ctx, 1); err != nil {
		t.Fatalf("SmartHuntVariant(1): %v", err)
	}
	joined := strings.Join(seenPaths, "\n")
	if !strings.Contains(joined, "/trending/movie/week?page=2") || !strings.Contains(joined, "/movie/top_rated?page=2") {
		t.Fatalf("expected SmartHuntVariant(1) to pull page 2 trending + top_rated, got:\n%s", joined)
	}

	seenPaths = nil
	if _, _, err := c.DiscoverMoviesPage(ctx, DiscoverFilter{
		Page:          1,
		Sort:          "popular",
		Genre:         "action",
		ExcludeGenres: []string{"horror", "animation", "action"},
		Countries:     []string{"kr", "jp", "XX"},
		Languages:     []string{"ko", "invalid"},
		MinRating:     7.0,
		MinVotes:      500,
		MinYear:       2024,
		MaxYear:       2018, // deliberately swapped to verify normalization
	}); err != nil {
		t.Fatalf("DiscoverMoviesPage extended: %v", err)
	}
	if len(seenPaths) != 1 {
		t.Fatalf("expected 1 extended TMDB call, got %d", len(seenPaths))
	}
	ext := seenPaths[0]
	for _, want := range []string{
		"with_genres=28",
		"without_genres=16%2C27",
		"with_origin_country=JP%7CKR",
		"with_original_language=ko",
		"vote_count.gte=500",
		"primary_release_date.gte=2018-01-01",
		"primary_release_date.lte=2024-12-31",
	} {
		if !strings.Contains(ext, want) {
			t.Errorf("extended TMDB query %q missing %q", ext, want)
		}
	}
}

package metadata

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

type stubRoundTripper func(*http.Request) (*http.Response, error)

func (f stubRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTMDBRejectsMalformedPosterAndBackdropPaths(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewClient(dbm, nil)
	svc.http = &http.Client{Transport: stubRoundTripper(func(r *http.Request) (*http.Response, error) {
		var body string
		switch {
		case strings.Contains(r.URL.Path, "/search/multi"):
			body = `{
				"results": [
					{
						"id": 101,
						"media_type": "movie",
						"title": "Clean Film",
						"release_date": "2025-01-01",
						"poster_path": "/valid_Poster-1.jpg",
						"backdrop_path": "/valid_Backdrop-2.jpg"
					},
					{
						"id": 102,
						"media_type": "movie",
						"title": "Injected Film",
						"release_date": "2025-01-01",
						"poster_path": "/../evil.jpg?x=1",
						"backdrop_path": "@evil.example/bg.jpg\" onload=\"alert(1)"
					},
					{
						"id": 103,
						"media_type": "movie",
						"title": "Subpath Film",
						"release_date": "2025-01-01",
						"poster_path": "/a/b.jpg",
						"backdrop_path": "//evil.example/bg.jpg"
					}
				]
			}`
		case strings.Contains(r.URL.Path, "/movie/102"):
			body = `{
				"id": 102,
				"title": "Injected Film",
				"release_date": "2025-01-01",
				"poster_path": "/bad?token=leak",
				"backdrop_path": "/bad#frag"
			}`
		default:
			body = `{}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})}

	hits, err := svc.SearchMulti(context.Background(), "film")
	if err != nil {
		t.Fatalf("SearchMulti: %v", err)
	}
	if len(hits) != 3 {
		t.Fatalf("expected 3 hits, got %d", len(hits))
	}
	if hits[0].PosterURL != "https://image.tmdb.org/t/p/w342/valid_Poster-1.jpg" {
		t.Fatalf("valid poster altered: %q", hits[0].PosterURL)
	}
	if hits[0].BackdropURL != "https://image.tmdb.org/t/p/w1280/valid_Backdrop-2.jpg" {
		t.Fatalf("valid backdrop altered: %q", hits[0].BackdropURL)
	}
	for _, idx := range []int{1, 2} {
		if hits[idx].PosterURL != "" {
			t.Fatalf("hit %d accepted malformed poster_path: %q", idx, hits[idx].PosterURL)
		}
		if hits[idx].BackdropURL != "" {
			t.Fatalf("hit %d accepted malformed backdrop_path: %q", idx, hits[idx].BackdropURL)
		}
	}

	detail, err := svc.LookupByID(context.Background(), "movie", 102)
	if err != nil {
		t.Fatalf("LookupByID: %v", err)
	}
	if detail.PosterURL != "" || detail.BackdropURL != "" {
		t.Fatalf("LookupByID accepted malformed image paths: poster=%q backdrop=%q", detail.PosterURL, detail.BackdropURL)
	}
}

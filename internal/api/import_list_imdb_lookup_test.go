package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type imdbLookupTransport func(*http.Request) (*http.Response, error)

func (f imdbLookupTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestIMDbLookupWorksWithAndWithoutASavedTMDBKey(t *testing.T) {
	srv := newInternalTestServer(t)
	ctx := context.Background()
	var gotPath, gotKey string
	resolver := &serverTMDBResolver{srv: srv, findClient: &http.Client{
		Transport: imdbLookupTransport(func(r *http.Request) (*http.Response, error) {
			gotPath, gotKey = r.URL.Path, r.URL.Query().Get("api_key")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"movie_results":[{"id":11,"title":"Star Wars","release_date":"1977-05-25"}],"tv_results":[]}`)),
				Request:    r,
			}, nil
		}),
	}}

	lookup := func(wantKey string) {
		t.Helper()
		gotPath, gotKey = "", ""
		hit, err := resolver.FindByIMDbID(ctx, "tt0076759", "movie")
		if err != nil {
			t.Fatal(err)
		}
		if hit == nil || hit.TMDBID != 11 || hit.MediaType != "movie" || hit.Year != 1977 {
			t.Fatalf("tt0076759 resolved to %+v, want TMDB movie 11", hit)
		}
		if gotPath != "/3/find/tt0076759" || gotKey != wantKey {
			t.Fatalf("request path %q used the wrong key or address", gotPath)
		}
	}

	lookup(fallbackTMDBReadKey)

	if err := srv.meta.SetTMDBKey(ctx, "saved-test-key"); err != nil {
		t.Fatal(err)
	}
	lookup("saved-test-key")
}

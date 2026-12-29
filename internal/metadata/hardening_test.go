package metadata_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/metadata"
)

func TestSearchMovieAndSearchMovieYearCacheKeysDoNotCollide(t *testing.T) {
	var calls atomic.Int32
	c := newTestMetaClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		q := req.URL.Query().Get("query")
		yr := req.URL.Query().Get("year")
		if q == "the matrix:1999" && yr == "" {
			return jsonResp(200, `{"results":[{"id":999,"title":"Wrong Colon Match","release_date":"2020-01-01"}]}`), nil
		}
		if q == "the matrix" && yr == "1999" {
			return jsonResp(200, `{"results":[{"id":603,"title":"The Matrix","release_date":"1999-03-31"}]}`), nil
		}
		return jsonResp(200, `{"results":[]}`), nil
	}))

	ctx := context.Background()
	h1, err := c.SearchMovies(ctx, "the matrix:1999")
	if err != nil || len(h1) != 1 || h1[0].TMDBID != 999 {
		t.Fatalf("SearchMovies unexpected: %+v err=%v", h1, err)
	}
	h2, err := c.SearchMovieYear(ctx, "the matrix", 1999)
	if err != nil || len(h2) != 1 || h2[0].TMDBID != 603 {
		t.Fatalf("SearchMovieYear poisoned by SearchMovies cache key: %+v err=%v", h2, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 distinct upstream calls, got %d", calls.Load())
	}
}

func TestCancelledRequestDoesNotNegativeCacheTVOrTheme(t *testing.T) {
	var tvCalls, themeCalls atomic.Int32
	c := newTestMetaClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		if req.URL.Host == "itunes.apple.com" {
			themeCalls.Add(1)
			return jsonResp(200, `{"results":[{"trackName":"Severance Main Title Theme","artistName":"Theodore Shapiro","collectionName":"Severance Original Soundtrack","previewUrl":"https://audio-ssl.itunes.apple.com/itunes-assets/theme.m4a"}]}`), nil
		}
		tvCalls.Add(1)
		return jsonResp(200, `{"id":95396,"name":"Severance","overview":"Test","first_air_date":"2022-02-18","seasons":[]}`), nil
	}))

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := c.TVDetails(canceledCtx, 95396); err == nil {
		t.Fatal("expected error for canceled TVDetails")
	}
	if prev := c.LookupThemePreview(canceledCtx, "Severance", "tv"); prev.Available {
		t.Fatalf("expected unavailable on canceled theme lookup, got %+v", prev)
	}

	// Subsequent healthy request must succeed and not hit a poisoned negative cache.
	det, err := c.TVDetails(context.Background(), 95396)
	if err != nil || det == nil || det.Name != "Severance" {
		t.Fatalf("healthy TVDetails failed after canceled call: det=%+v err=%v", det, err)
	}
	prev := c.LookupThemePreview(context.Background(), "Severance", "tv")
	if !prev.Available || prev.PreviewURL == "" {
		t.Fatalf("healthy LookupThemePreview poisoned by canceled call: %+v", prev)
	}
	if tvCalls.Load() < 1 || themeCalls.Load() < 1 {
		t.Fatalf("expected upstream calls after cancel, got tv=%d theme=%d", tvCalls.Load(), themeCalls.Load())
	}
}

func TestCreditsEscapesKeyNeverLeaksAndTruncatesUTF8Safely(t *testing.T) {
	secret := "KEY&inject=1#frag"
	multiByteBio := strings.Repeat("日本語テスト😀", 150) // >700 runes and multi-byte
	var seenQuery string
	c := newTestMetaClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seenQuery = req.URL.RawQuery
		if strings.Contains(req.URL.Path, "/person/42") {
			return jsonResp(200, `{"id":42,"name":"Actor","biography":"`+multiByteBio+`","combined_credits":{"cast":[],"crew":[]}}`), nil
		}
		return nil, errors.New("dial failed for " + req.URL.String())
	}))
	ctx := context.Background()
	if err := c.SetTMDBKey(ctx, secret); err != nil {
		t.Fatalf("SetTMDBKey: %v", err)
	}

	_, err := c.TitleCredits(ctx, "movie", 603)
	if err == nil {
		t.Fatal("expected error on failed credits fetch")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "inject=1") {
		t.Fatalf("API key leaked in TitleCredits error: %q", err.Error())
	}
	if strings.Contains(seenQuery, "inject=1") {
		t.Fatalf("API key was not query-escaped in URL: %q", seenQuery)
	}

	pf, err := c.PersonFilmography(ctx, 42)
	if err != nil {
		t.Fatalf("PersonFilmography: %v", err)
	}
	if !utf8.ValidString(pf.Biography) {
		t.Fatalf("biography truncation produced invalid UTF-8")
	}
	if len([]rune(pf.Biography)) > 701 {
		t.Fatalf("expected biography capped at 700 runes + ellipsis, got %d runes", len([]rune(pf.Biography)))
	}
}

func TestIsAllowedThemePreviewHostRejectsMalformed(t *testing.T) {
	bad := []string{
		"",
		"http://audio-ssl.itunes.apple.com/a.m4a",
		"https://.mzstatic.com/a.m4a",
		"https://.itunes.apple.com/a.m4a",
		"https://user:pass@audio-ssl.itunes.apple.com/a.m4a",
		"https://audio-ssl.itunes.apple.com:8443/a.m4a",
		"https://evil-mzstatic.com/a.m4a",
	}
	for _, u := range bad {
		if metadata.IsAllowedThemePreviewHost(u) {
			t.Fatalf("expected rejected theme preview URL: %q", u)
		}
	}
	good := []string{
		"https://audio-ssl.itunes.apple.com/itunes-assets/test.m4a",
		"https://audio-ssl.itunes.apple.com:443/itunes-assets/test.m4a",
		"https://a1.mzstatic.com/preview.m4a",
	}
	for _, u := range good {
		if !metadata.IsAllowedThemePreviewHost(u) {
			t.Fatalf("expected allowed theme preview URL: %q", u)
		}
	}
}

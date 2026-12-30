package metadata_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/metadata"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newTestMetaClient(t *testing.T, rt http.RoundTripper) *metadata.Client {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	c := metadata.NewClient(dbm, nil)
	metadata.SetTransportForTest(c, rt)
	return c
}

func jsonResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestTVDetailsParsesAndSanitizes(t *testing.T) {
	longName := strings.Repeat("A", 250)
	c := newTestMetaClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "https" || req.URL.Host != "api.themoviedb.org" {
			t.Fatalf("host not pinned: %s", req.URL.String())
		}
		switch {
		case strings.HasSuffix(req.URL.Path, "/3/tv/95396"):
			return jsonResp(200, `{
				"id":95396,
				"name":"Severance\u0007\nTest",
				"overview":"Work-life\u0000balance",
				"poster_path":"/pPHpeI2X1qEd1CS1SeyrdhZ4qnT.jpg",
				"first_air_date":"2022-02-18",
				"seasons":[{"season_number":1,"episode_count":9,"name":"Season 1","air_date":"2022-02-18"}]
			}`), nil
		case strings.HasSuffix(req.URL.Path, "/3/tv/95396/season/1"):
			return jsonResp(200, `{
				"season_number":1,
				"name":"Season 1",
				"episodes":[
					{"season_number":1,"episode_number":1,"name":"`+longName+`","air_date":"2022-02-18","overview":"Ep1"},
					{"season_number":1,"episode_number":2,"name":"Bad\r\nDate","air_date":"2026-02-30","overview":"Ep2"}
				]
			}`), nil
		default:
			return jsonResp(404, `{}`), nil
		}
	}))

	ctx := context.Background()
	det, err := c.TVDetails(ctx, 95396)
	if err != nil {
		t.Fatalf("TVDetails: %v", err)
	}
	if det.PosterURL != "https://image.tmdb.org/t/p/w342/pPHpeI2X1qEd1CS1SeyrdhZ4qnT.jpg" {
		t.Fatalf("poster mismatch: %q", det.PosterURL)
	}
	if strings.ContainsAny(det.Name, "\x07\n") || strings.ContainsRune(det.Overview, '\x00') {
		t.Fatalf("control chars survived: name=%q ov=%q", det.Name, det.Overview)
	}

	se, err := c.TVSeason(ctx, 95396, 1)
	if err != nil {
		t.Fatalf("TVSeason: %v", err)
	}
	if len(se.Episodes) != 2 {
		t.Fatalf("expected 2 eps, got %d", len(se.Episodes))
	}
	if len(se.Episodes[0].Name) != 200 {
		t.Fatalf("expected name truncated to 200 runes, got %d", len(se.Episodes[0].Name))
	}
	if se.Episodes[1].AirDate != "" {
		t.Fatalf("expected invalid date cleared, got %q", se.Episodes[1].AirDate)
	}
}

func TestTMDBRedirectNotFollowedAndBodyCap(t *testing.T) {
	calls := 0
	c := newTestMetaClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		resp := jsonResp(302, "")
		resp.Header.Set("Location", "http://169.254.169.254/latest/meta-data/")
		return resp, nil
	}))
	if _, err := c.TVDetails(context.Background(), 123); !errors.Is(err, metadata.ErrTMDBUnavailable) {
		t.Fatalf("expected ErrTMDBUnavailable on redirect, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 call (redirect refused), got %d", calls)
	}

	// Body > 2 MiB rejected
	big := bytes.Repeat([]byte("a"), (2<<20)+100)
	c2 := newTestMetaClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(big))}, nil
	}))
	if _, err := c2.TVDetails(context.Background(), 456); !errors.Is(err, metadata.ErrTMDBUnavailable) {
		t.Fatalf("expected ErrTMDBUnavailable on >2MiB body, got %v", err)
	}
}

func TestTMDBErrorNeverContainsKey(t *testing.T) {
	secretKey := "SUPER_SECRET_CUSTOM_TMDB_KEY_999"
	c := newTestMetaClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp: i/o timeout for " + req.URL.String())
	}))
	ctx := context.Background()
	if err := c.SetTMDBKey(ctx, secretKey); err != nil {
		t.Fatalf("SetTMDBKey: %v", err)
	}
	_, err := c.SearchMulti(ctx, "severance")
	if !errors.Is(err, metadata.ErrTMDBUnavailable) {
		t.Fatalf("expected ErrTMDBUnavailable, got %v", err)
	}
	if strings.Contains(err.Error(), secretKey) {
		t.Fatalf("TMDB API key leaked in error: %q", err.Error())
	}

	cAuth := newTestMetaClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResp(401, `{"status_message":"Invalid API key"}`), nil
	}))
	_ = cAuth.SetTMDBKey(ctx, secretKey)
	_, err = cAuth.TVDetails(ctx, 100)
	if !errors.Is(err, metadata.ErrTMDBAuth) || strings.Contains(err.Error(), secretKey) {
		t.Fatalf("expected ErrTMDBAuth without key, got %v", err)
	}
}

func TestSafePosterURL(t *testing.T) {
	good := []string{
		"https://image.tmdb.org/t/p/w342/abc123.jpg",
		"https://image.tmdb.org/t/p/w500/pPHpeI2X1qEd1CS1SeyrdhZ4qnT.jpg",
		"https://image.tmdb.org/t/p/original/test_1.png",
	}
	for _, u := range good {
		if got := metadata.SafePosterURL(u); got != u {
			t.Fatalf("expected accepted %q, got %q", u, got)
		}
	}
	bad := []string{
		"http://image.tmdb.org/t/p/w342/abc.jpg",
		"https://evil.com/t/p/w342/abc.jpg",
		"javascript:alert(1)",
		"https://image.tmdb.org/t/p/w342/../secret.jpg",
		"https://image.tmdb.org/t/p/w342/abc.jpg?track=1",
		"https://image.tmdb.org/t/p/w342/" + strings.Repeat("a", 300) + ".jpg",
	}
	for _, u := range bad {
		if got := metadata.SafePosterURL(u); got != "" {
			t.Fatalf("expected rejected %q, got %q", u, got)
		}
	}
}

package indexers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func newCycle53Service(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { dbm.Close() })
	return NewService(dbm, nil)
}

func TestParseRetryAfterClampsAndOverflow_cycle53(t *testing.T) {
	future := time.Now().Add(10 * time.Minute).UTC().Format(http.TimeFormat)
	farFuture := time.Now().Add(72 * time.Hour).UTC().Format(http.TimeFormat)
	past := time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)
	cases := []struct {
		in       string
		min, max time.Duration
	}{
		{"", 2 * time.Minute, 2 * time.Minute},
		{"0", 2 * time.Minute, 2 * time.Minute},
		{"-30", 2 * time.Minute, 2 * time.Minute},
		{"5", 2 * time.Minute, 2 * time.Minute},
		{"300", 5 * time.Minute, 5 * time.Minute},
		{"3600", time.Hour, time.Hour},
		{"86400", time.Hour, time.Hour},
		// Previously time.Duration(secs)*time.Second overflowed: this wrapped to ~16m40s.
		{"18446745074", time.Hour, time.Hour},
		// Previously wrapped negative and fell to the 2-minute floor.
		{"9223372037", time.Hour, time.Hour},
		// Too large for int64 at all: still an absurd "wait a long time", not 2 minutes.
		{"99999999999999999999999", time.Hour, time.Hour},
		{"abc", 2 * time.Minute, 2 * time.Minute},
		{future, 9 * time.Minute, 10 * time.Minute},
		{farFuture, time.Hour, time.Hour},
		{past, 2 * time.Minute, 2 * time.Minute},
	}
	for _, c := range cases {
		got := parseRetryAfter(c.in)
		if got < c.min || got > c.max {
			t.Errorf("parseRetryAfter(%q) = %v, want in [%v, %v]", c.in, got, c.min, c.max)
		}
	}
}

func TestSearchDecodesLatin1DeclaredFeed_cycle53(t *testing.T) {
	// "Amélie" encoded as ISO-8859-1 (0xE9), as older Newznab installs emit.
	body := "<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?>\n" +
		"<rss version=\"2.0\" xmlns:newznab=\"http://www.newznab.com/DTD/2010/feeds/attributes/\"><channel>" +
		"<item><title>Am\xe9lie.2001.1080p.BluRay.x264-GRP</title><link>https://ix.example/get/1</link>" +
		"<newznab:attr name=\"size\" value=\"10737418240\"/></item>" +
		"<item><title>Windows\x92Quote.2001.720p-GRP</title><link>https://ix.example/get/2</link></item>" +
		"</channel></rss>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml; charset=ISO-8859-1")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	svc := newCycle53Service(t)
	svc.client = srv.Client()
	ix, err := svc.Add(context.Background(), AddIndexerInput{Name: "Latin1", Protocol: "newznab", BaseURL: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	results, _, err := svc.SearchAll(context.Background(), "Amelie", "1080p-direct")
	if err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	if len(results) != 2 {
		after, _, _ := svc.getWithKey(context.Background(), ix.ID)
		t.Fatalf("expected 2 results from ISO-8859-1 feed, got %d (last_error=%q)", len(results), after.LastError)
	}
	if results[0].Title != "Amélie.2001.1080p.BluRay.x264-GRP" {
		t.Fatalf("Latin-1 title not transcoded: %q", results[0].Title)
	}
	if results[0].SizeGB < 9.9 || results[0].SizeGB > 10.1 {
		t.Fatalf("expected ~10 GB from newznab:attr size, got %.2f", results[0].SizeGB)
	}
	after, _, _ := svc.getWithKey(context.Background(), ix.ID)
	if after.HealthStatus != "healthy" {
		t.Fatalf("expected healthy after Latin-1 feed, got %q (%q)", after.HealthStatus, after.LastError)
	}
}

func TestSearchHTMLPageIsFailureNotHealthyZeroResults_cycle53(t *testing.T) {
	cases := map[string]struct {
		ct   string
		body string
	}{
		// Well-formed XHTML used to decode into an empty rssFeed and be recorded as a healthy 0-result search.
		"wellformed-xhtml-no-ct": {"", `<!DOCTYPE html><html><head><title>Sign in</title></head><body><p>Please log in</p></body></html>`},
		"xml-prolog-xhtml":       {"application/xml", `<?xml version="1.0"?><html xmlns="http://www.w3.org/1999/xhtml"><body><p>Login</p></body></html>`},
		// Malformed HTML used to surface an opaque "xml decode: XML syntax error" instead of a useful hint.
		"malformed-html": {"text/html; charset=utf-8", `<!DOCTYPE html><html><head><meta charset=utf-8><title>Just a moment...</title></head><body><br></body></html>`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if c.ct != "" {
					w.Header().Set("Content-Type", c.ct)
				}
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			svc := newCycle53Service(t)
			svc.client = srv.Client()
			ix, err := svc.Add(context.Background(), AddIndexerInput{Name: "HTML", Protocol: "torznab", BaseURL: srv.URL, APIKey: "k"})
			if err != nil {
				t.Fatal(err)
			}
			_, _, _ = svc.SearchAll(context.Background(), "Dune", "1080p-direct")
			after, _, _ := svc.getWithKey(context.Background(), ix.ID)
			if after.HealthStatus == "healthy" || after.ConsecutiveFailures != 1 {
				t.Fatalf("HTML page must count as a failure, got status=%q fails=%d", after.HealthStatus, after.ConsecutiveFailures)
			}
			if !strings.Contains(after.LastError, "HTML page") {
				t.Fatalf("expected HTML-page hint, got %q", after.LastError)
			}

			res, err := svc.TestFeed(context.Background(), "torznab", srv.URL, "k")
			if err != nil {
				t.Fatal(err)
			}
			if res.OK || !strings.Contains(res.Detail, "HTML page") {
				t.Fatalf("TestFeed should flag HTML page, got %+v", res)
			}
		})
	}
}

func TestCircuitBreakerSuccessResetsAndRaceSafe_cycle53(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<rss><channel><item><title>A</title><link>https://x/1</link><size>1073741824</size></item></channel></rss>`))
	}))
	defer srv.Close()
	svc := newCycle53Service(t)
	svc.client = srv.Client()
	ix, err := svc.Add(context.Background(), AddIndexerInput{Name: "Flaky", Protocol: "newznab", BaseURL: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}

	// Concurrent failing searches: each increments under the serialized write lock (no lost updates, -race clean).
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _ = svc.SearchAll(context.Background(), "x", "1080p-direct")
		}()
	}
	wg.Wait()
	mid, _, _ := svc.getWithKey(context.Background(), ix.ID)
	if mid.ConsecutiveFailures != 2 || mid.HealthStatus != "degraded" || mid.CooldownUntil != nil {
		t.Fatalf("after 2 failures want degraded/2/no cooldown, got %+v", mid)
	}
	_, _, _ = svc.SearchAll(context.Background(), "x", "1080p-direct")
	cd, _, _ := svc.getWithKey(context.Background(), ix.ID)
	if cd.HealthStatus != "cooldown" || cd.CooldownUntil == nil {
		t.Fatalf("third failure should trip the breaker, got %+v", cd)
	}

	// Cooldown elapses -> next success fully resets the breaker.
	_, _ = svc.db.Main.Exec("UPDATE indexers SET cooldown_until = ? WHERE id = ?", time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), ix.ID)
	fail.Store(false)
	res, _, err := svc.SearchAll(context.Background(), "x", "1080p-direct")
	if err != nil || len(res) != 1 {
		t.Fatalf("expected 1 result after recovery, got %d err=%v", len(res), err)
	}
	ok, _, _ := svc.getWithKey(context.Background(), ix.ID)
	if ok.HealthStatus != "healthy" || ok.ConsecutiveFailures != 0 || ok.CooldownUntil != nil || ok.LastError != "" {
		t.Fatalf("success must reset breaker, got %+v", ok)
	}
}

func TestRetryAfterHTTPDateHonoredOn429_cycle53(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", time.Now().Add(30*time.Minute).UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	svc := newCycle53Service(t)
	svc.client = srv.Client()
	ix, err := svc.Add(context.Background(), AddIndexerInput{Name: "Limited", Protocol: "torznab", BaseURL: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, _ = svc.SearchAll(context.Background(), "x", "1080p-direct")
	after, _, _ := svc.getWithKey(context.Background(), ix.ID)
	if after.CooldownUntil == nil {
		t.Fatalf("expected cooldown, got %+v", after)
	}
	until, err := time.Parse(time.RFC3339Nano, *after.CooldownUntil)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(until); d < 28*time.Minute || d > 31*time.Minute {
		t.Fatalf("expected ~30m cooldown from HTTP-date Retry-After, got %v", d)
	}
}

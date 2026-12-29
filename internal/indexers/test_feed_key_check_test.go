package indexers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

const testCapsXML = `<?xml version="1.0" encoding="UTF-8"?><caps><server title="Quirky"/><categories><category id="2000" name="Movies"/></categories></caps>`

const testOneItemFeed = `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><item><title>Some.Release.1080p</title><link>http://example.test/a.nzb</link></item></channel></rss>`

// capsOpenIndexer answers t=caps for anyone, like most indexers, and hands every other request to search.
func capsOpenIndexer(t *testing.T, searches *atomic.Int32, search http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		if r.URL.Query().Get("t") == "caps" {
			_, _ = w.Write([]byte(testCapsXML))
			return
		}
		if searches != nil {
			searches.Add(1)
		}
		search(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newKeyCheckService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { dbm.Close() })
	return NewService(dbm, nil)
}

func TestTestFeedNoticesAKeyTheCapsAnswerDidNotCheck(t *testing.T) {
	var searches atomic.Int32
	srv := capsOpenIndexer(t, &searches, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apikey") != "GOODKEY1234" {
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><error code="100" description="Incorrect user credentials for ` + r.URL.Query().Get("apikey") + `"/>`))
			return
		}
		if r.URL.Query().Get("limit") != "1" {
			t.Errorf("key check asked for limit=%q, want 1", r.URL.Query().Get("limit"))
		}
		_, _ = w.Write([]byte(testOneItemFeed))
	})
	svc := newKeyCheckService(t)
	svc.client = srv.Client()
	ctx := context.Background()

	bad, err := svc.TestFeed(ctx, "newznab", srv.URL, "WRONGKEY9876")
	if err != nil {
		t.Fatalf("TestFeed: %v", err)
	}
	if bad.OK || !strings.Contains(bad.Detail, "did not accept this API key") {
		t.Fatalf("wrong key passed the test: %+v", bad)
	}
	if strings.Contains(bad.Detail, "WRONGKEY9876") {
		t.Fatalf("the key was repeated in the answer: %q", bad.Detail)
	}

	none, err := svc.TestFeed(ctx, "newznab", srv.URL, "")
	if err != nil {
		t.Fatalf("TestFeed: %v", err)
	}
	if none.OK || !strings.Contains(none.Detail, "needs an API key") {
		t.Fatalf("missing key passed the test: %+v", none)
	}

	searches.Store(0)
	good, err := svc.TestFeed(ctx, "newznab", srv.URL, "GOODKEY1234")
	if err != nil {
		t.Fatalf("TestFeed: %v", err)
	}
	if !good.OK || good.ServerTitle != "Quirky" {
		t.Fatalf("right key failed the test: %+v", good)
	}
	if n := searches.Load(); n != 1 {
		t.Fatalf("key check made %d search requests, want exactly 1", n)
	}

	ix, err := svc.Add(ctx, AddIndexerInput{Name: "WrongKey", Protocol: "newznab", BaseURL: srv.URL, APIKey: "WRONGKEY9876"})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	tested, err := svc.Test(ctx, ix.ID)
	if err != nil {
		t.Fatalf("Test: %v", err)
	}
	if tested.HealthStatus == "healthy" || strings.Contains(tested.LastError, "WRONGKEY9876") {
		t.Fatalf("saved indexer with a wrong key: status=%q last_error=%q", tested.HealthStatus, tested.LastError)
	}
}

func TestTestFeedKeyCheckReadsRefusalsAndLimits(t *testing.T) {
	svc := newKeyCheckService(t)
	ctx := context.Background()

	forbidden := capsOpenIndexer(t, nil, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`<error code="100" description="Incorrect user credentials"/>`))
	})
	svc.client = forbidden.Client()
	res, err := svc.TestFeed(ctx, "newznab", forbidden.URL, "SOMEKEY12345")
	if err != nil || res.OK || !strings.Contains(res.Detail, "did not accept this API key") {
		t.Fatalf("HTTP 403 on the key check: res=%+v err=%v", res, err)
	}

	limit := capsOpenIndexer(t, nil, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<error code="500" description="Request limit reached"/>`))
	})
	res, err = svc.TestFeed(ctx, "newznab", limit.URL, "SOMEKEY12345")
	if err != nil || res.OK || res.RetryAfter != time.Hour || !strings.Contains(res.Detail, "request limit is reached") {
		t.Fatalf("limit on the key check: res=%+v err=%v", res, err)
	}

	limit429 := capsOpenIndexer(t, nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	res, err = svc.TestFeed(ctx, "newznab", limit429.URL, "SOMEKEY12345")
	if err != nil || res.OK || res.RetryAfter != 10*time.Minute {
		t.Fatalf("HTTP 429 on the key check: res=%+v err=%v", res, err)
	}
}

func TestTestFeedKeyCheckDoesNotFailAWorkingIndexer(t *testing.T) {
	svc := newKeyCheckService(t)
	ctx := context.Background()
	answers := map[string]http.HandlerFunc{
		"missing parameter": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`<error code="200" description="Missing parameter (q)"/>`))
		},
		"server error": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"not xml":      func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("hello")) },
		"empty feed": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`<rss version="2.0"><channel></channel></rss>`))
		},
		"caps for everything": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(testCapsXML)) },
	}
	for name, h := range answers {
		srv := capsOpenIndexer(t, nil, h)
		svc.client = srv.Client()
		res, err := svc.TestFeed(ctx, "torznab", srv.URL, "SOMEKEY12345")
		if err != nil || !res.OK {
			t.Errorf("%s: a reachable indexer failed the test: res=%+v err=%v", name, res, err)
		}
	}
}

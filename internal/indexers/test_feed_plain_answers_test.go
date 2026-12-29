package indexers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func plainAnswerService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbm.Close() })
	return NewService(dbm, nil)
}

func xmlErrorServer(t *testing.T, code, desc string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprintf(w, `<?xml version="1.0"?><error code="%s" description="%s"/>`, code, desc)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A wrong or missing API key is named as such, not as "rejected credentials/request".
func TestTestFeedNamesAWrongOrMissingAPIKey(t *testing.T) {
	svc := plainAnswerService(t)
	srv := xmlErrorServer(t, "100", "Incorrect user credentials")

	res, err := svc.TestFeed(context.Background(), "newznab", srv.URL, "not-the-key")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || !strings.Contains(res.Detail, "API key") || strings.Contains(res.Detail, "credentials/request") {
		t.Fatalf("wrong key detail = %q, want a plain sentence about the API key", res.Detail)
	}
	res, err = svc.TestFeed(context.Background(), "newznab", srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || !strings.Contains(res.Detail, "needs an API key") {
		t.Fatalf("missing key detail = %q, want it to say the indexer needs an API key", res.Detail)
	}
}

// A used-up daily limit is not a broken indexer: the test says so, and a saved indexer waits
// instead of being marked as failing.
func TestTestFeedNamesAReachedLimit(t *testing.T) {
	svc := plainAnswerService(t)
	srv := xmlErrorServer(t, "500", "Request limit reached")

	res, err := svc.TestFeed(context.Background(), "newznab", srv.URL, "key")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || !strings.Contains(strings.ToLower(res.Detail), "limit") || strings.Contains(res.Detail, "credentials") || res.RetryAfter <= 0 {
		t.Fatalf("limit detail = %q retry %v, want a plain limit sentence with a wait", res.Detail, res.RetryAfter)
	}

	ix, err := svc.Add(context.Background(), AddIndexerInput{Name: "Limited", Protocol: "newznab", BaseURL: srv.URL, APIKey: "key"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.Test(context.Background(), ix.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.HealthStatus != "cooldown" || got.CooldownUntil == nil {
		t.Fatalf("saved indexer at its limit = %q cooldown %v, want a cooldown until the limit resets", got.HealthStatus, got.CooldownUntil)
	}
}

// Prowlarr's own address (not one of its indexers) is recognised on any port.
func TestTestFeedRecognisesProwlarrsOwnAddress(t *testing.T) {
	svc := plainAnswerService(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("X-Application-Version", "3.1.0.5799")
		fmt.Fprint(w, `{"current": "v1", "deprecated": []}`)
	}))
	defer srv.Close()

	res, err := svc.TestFeed(context.Background(), "torznab", srv.URL, "key")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || !res.Prowlarr || !strings.Contains(res.Detail, "Prowlarr") {
		t.Fatalf("Prowlarr address detail = %q, want it to explain this is Prowlarr itself", res.Detail)
	}
}

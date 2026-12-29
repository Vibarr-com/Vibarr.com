package indexers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// statusErrorIndexer sends each API error with a matching HTTP status, as some indexer software does.
func statusErrorIndexer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestUnsupportedIDSearchSentWithAnErrorStatusIsNotHeldAgainstTheIndexer(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"incorrect parameter":    {http.StatusBadRequest, `<error code="201" description="Incorrect parameter"/>`},
		"no such function":       {http.StatusNotFound, `<error code="202" description="No such function"/>`},
		"function not available": {http.StatusBadRequest, `<error code="203" description="Function not available"/>`},
		"missing parameter":      {http.StatusBadRequest, `<error code="200" description="Missing parameter"/>`},
	} {
		srv := statusErrorIndexer(t, tc.status, tc.body)
		svc := newKeyCheckService(t)
		svc.client = srv.Client()
		ctx := context.Background()
		ix, err := svc.Add(ctx, AddIndexerInput{Name: "StatusCodes", Protocol: "newznab", BaseURL: srv.URL, APIKey: "k"})
		if err != nil {
			t.Fatalf("%s: Add: %v", name, err)
		}
		for i := 0; i < 3; i++ {
			report := &SearchReport{}
			results, _, err := svc.SearchMovieByTMDB(WithSearchReport(ctx, report), 603, "")
			if err != nil || len(results) != 0 {
				t.Fatalf("%s: results=%d err=%v", name, len(results), err)
			}
			if failed, why := report.AllFailed(); failed {
				t.Fatalf("%s: ID search counted as a failed search: %s", name, why)
			}
		}
		got, _, err := svc.getWithKey(ctx, ix.ID)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.ConsecutiveFailures != 0 || got.CooldownUntil != nil || got.HealthStatus != "healthy" {
			t.Errorf("%s: failures=%d status=%q cooldown=%v last_error=%q", name, got.ConsecutiveFailures, got.HealthStatus, got.CooldownUntil != nil, got.LastError)
		}
	}
}

func TestErrorStatusWithAnIndexerErrorStillCountsForTextSearches(t *testing.T) {
	srv := statusErrorIndexer(t, http.StatusBadRequest, `<error code="201" description="Incorrect parameter"/>`)
	svc := newKeyCheckService(t)
	svc.client = srv.Client()
	ctx := context.Background()
	ix, err := svc.Add(ctx, AddIndexerInput{Name: "StatusCodes", Protocol: "newznab", BaseURL: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, _, err := svc.SearchAll(ctx, "anything", ""); err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	got, _, err := svc.getWithKey(ctx, ix.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ConsecutiveFailures != 1 || !strings.Contains(got.LastError, "Incorrect parameter") {
		t.Fatalf("failures=%d last_error=%q, want 1 and the indexer's own words", got.ConsecutiveFailures, got.LastError)
	}
}

func TestQuotaErrorSentWithAnErrorStatusBacksOffForAnHour(t *testing.T) {
	srv := statusErrorIndexer(t, http.StatusBadRequest, `<error code="501" description="Download limit reached"/>`)
	svc := newKeyCheckService(t)
	svc.client = srv.Client()
	ctx := context.Background()
	ix, err := svc.Add(ctx, AddIndexerInput{Name: "StatusCodes", Protocol: "newznab", BaseURL: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, _, err := svc.SearchAll(ctx, "anything", ""); err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	got, _, err := svc.getWithKey(ctx, ix.ID)
	if err != nil || got.CooldownUntil == nil {
		t.Fatalf("no cooldown: %+v err=%v", got, err)
	}
	until, err := time.Parse(indexerTimeFormat, *got.CooldownUntil)
	if err != nil || time.Until(until) < 50*time.Minute {
		t.Fatalf("cooldown_until=%q (%v), want about an hour", *got.CooldownUntil, err)
	}
}

func TestRefusalSentWithHTTP403ShowsTheIndexersOwnWords(t *testing.T) {
	srv := statusErrorIndexer(t, http.StatusForbidden, `<error code="101" description="Account suspended"/>`)
	svc := newKeyCheckService(t)
	svc.client = srv.Client()
	ctx := context.Background()
	ix, err := svc.Add(ctx, AddIndexerInput{Name: "Suspended", Protocol: "newznab", BaseURL: srv.URL, APIKey: "QZ7RT41XW9PL"})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, _, err := svc.SearchAll(ctx, "anything", ""); err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	got, _, err := svc.getWithKey(ctx, ix.ID)
	if err != nil || got.CooldownUntil == nil {
		t.Fatalf("no cooldown: %+v err=%v", got, err)
	}
	if !strings.Contains(got.LastError, "Account suspended") {
		t.Fatalf("last_error = %q, want the indexer's own words", got.LastError)
	}
	until, err := time.Parse(indexerTimeFormat, *got.CooldownUntil)
	if left := time.Until(until); err != nil || left < 14*time.Minute || left > 16*time.Minute {
		t.Fatalf("cooldown %s (%v), want 15 minutes", left.Round(time.Second), err)
	}
}

func TestPlainHTTP403KeepsItsAnswer(t *testing.T) {
	srv := statusErrorIndexer(t, http.StatusForbidden, `Forbidden`)
	svc := newKeyCheckService(t)
	svc.client = srv.Client()
	ctx := context.Background()
	ix, err := svc.Add(ctx, AddIndexerInput{Name: "Plain403", Protocol: "newznab", BaseURL: srv.URL, APIKey: "QZ7RT41XW9PL"})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, _, err := svc.SearchAll(ctx, "anything", ""); err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	got, _, err := svc.getWithKey(ctx, ix.ID)
	if err != nil || got.CooldownUntil == nil || !strings.Contains(got.LastError, "invalid API key or access denied") {
		t.Fatalf("plain 403: %+v err=%v", got, err)
	}
}

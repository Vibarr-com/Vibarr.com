package apps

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

func TestPollQueuesPerAppExponentialBackoff(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	var hits atomic.Int32
	var shouldFail atomic.Bool
	shouldFail.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if shouldFail.Load() {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"rate limited"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"totalRecords":0,"records":[]}`))
	}))
	defer srv.Close()

	svc := NewService(dbm)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	svc.nowFunc = func() time.Time { return now }

	if svc.HasEnabledQueueApps(context.Background()) {
		t.Fatal("expected HasEnabledQueueApps=false with no apps")
	}

	app, err := svc.Create(context.Background(), CreateInput{
		AppType: "sonarr",
		Name:    "Sonarr Test",
		BaseURL: srv.URL,
		APIKey:  "test-key",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !svc.HasEnabledQueueApps(context.Background()) {
		t.Fatal("expected HasEnabledQueueApps=true after creating Sonarr")
	}

	// First call hits upstream and triggers 30s backoff.
	_, errs := svc.PollQueues(context.Background())
	if len(errs) != 1 || hits.Load() != 1 {
		t.Fatalf("expected 1 hit and 1 error, got hits=%d errs=%v", hits.Load(), errs)
	}

	// Subsequent calls within 30s MUST NOT hit upstream.
	now = now.Add(15 * time.Second)
	_, errs = svc.PollQueues(context.Background())
	if hits.Load() != 1 {
		t.Fatalf("expected backoff to suppress upstream hit, got hits=%d", hits.Load())
	}
	if len(errs) != 1 || !strings.Contains(errs[0], "backing off") {
		t.Fatalf("expected backoff status message, got %v", errs)
	}

	// After 31s it tries again and escalates backoff to 60s.
	now = now.Add(16 * time.Second)
	_, _ = svc.PollQueues(context.Background())
	if hits.Load() != 2 {
		t.Fatalf("expected retry after 30s cooldown, got hits=%d", hits.Load())
	}
	now = now.Add(45 * time.Second)
	_, _ = svc.PollQueues(context.Background())
	if hits.Load() != 2 {
		t.Fatalf("expected 60s second backoff to suppress hit at +45s, got hits=%d", hits.Load())
	}

	// Recovery clears backoff completely.
	shouldFail.Store(false)
	now = now.Add(20 * time.Second)
	_, errs = svc.PollQueues(context.Background())
	if hits.Load() != 3 || len(errs) != 0 {
		t.Fatalf("expected clean recovery at +65s, got hits=%d errs=%v", hits.Load(), errs)
	}

	// ResetPollBackoff clears immediately even if failing.
	shouldFail.Store(true)
	_, _ = svc.PollQueues(context.Background())
	svc.ResetPollBackoff(app.ID)
	shouldFail.Store(false)
	_, errs = svc.PollQueues(context.Background())
	if hits.Load() != 5 || len(errs) != 0 {
		t.Fatalf("expected immediate retry after ResetPollBackoff, got hits=%d errs=%v", hits.Load(), errs)
	}
}

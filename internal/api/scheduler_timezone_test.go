package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestSchedulerFollowsConfiguredTimezone(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 0, dir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	if _, err := dbm.Main.ExecContext(context.Background(),
		`INSERT INTO settings(namespace, key, value_json, updated_at) VALUES ('general', 'timezone', '"Asia/Tokyo"', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed timezone: %v", err)
	}
	bus := events.NewBus(dbm)
	s := NewServer(cfg, dbm, auth.NewService(dbm, 168), bus, jobs.NewQueue(dbm))
	if got := s.scheduler.Location().String(); got != "Asia/Tokyo" {
		t.Fatalf("after start the scheduler uses %q, want Asia/Tokyo", got)
	}

	req := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", strings.NewReader(`{"timezone":"Europe/Berlin"}`))
	rec := httptest.NewRecorder()
	s.handlePatchSettings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH settings: %d %s", rec.Code, rec.Body.String())
	}
	if got := s.scheduler.Location().String(); got != "Europe/Berlin" {
		t.Fatalf("after saving the scheduler uses %q, want Europe/Berlin", got)
	}
}

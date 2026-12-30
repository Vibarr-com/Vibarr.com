package api_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

// An install whose owner was created before first-run setup recorded its completion has an owner
// account, a saved Desktop Mode lock and no setup_completed row. After a restart it must count as
// set up, so the lock can no longer be removed inside the live app.
func TestExistingOwnerCountsAsSetUpAfterRestart(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	start := func() *httptest.Server {
		srv := api.NewServer(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
		ts := httptest.NewServer(srv.Handler())
		t.Cleanup(ts.Close)
		return ts
	}
	settingRow := func(key string) string {
		var raw string
		_ = dbm.ReadMain().QueryRow("SELECT value_json FROM settings WHERE namespace = 'general' AND key = ?", key).Scan(&raw)
		return raw
	}

	first := start()
	if got := settingRow("setup_completed"); got != "" {
		t.Fatalf("a fresh install without an owner must not count as set up, got %q", got)
	}
	resp, err := http.Post(first.URL+"/api/v1/auth/setup", "application/json",
		bytes.NewBufferString(`{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("owner setup: err=%v resp=%v", err, resp)
	}
	cookies := resp.Cookies()
	resp.Body.Close()
	first.Close()

	if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM settings WHERE namespace = 'general' AND key = 'setup_completed'"); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'desktop_locked_off', 'true', '2026-01-01T00:00:00Z') " +
			"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json")
		return err
	}); err != nil {
		t.Fatalf("seed old-style settings: %v", err)
	}

	second := start()
	if got := settingRow("setup_completed"); got != "true" {
		t.Fatalf("an install with an owner must count as set up after a restart, setup_completed = %q", got)
	}
	patch := func(body string) (int, string) {
		req, _ := http.NewRequest(http.MethodPatch, second.URL+"/api/v1/settings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("PATCH settings: %v", err)
		}
		defer r.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		detail, _ := out["detail"].(string)
		return r.StatusCode, detail
	}
	if code, detail := patch(`{"desktop_locked_off":false}`); code != http.StatusForbidden {
		t.Fatalf("removing the Desktop Mode lock on an upgraded install = %d %q, want 403", code, detail)
	}
	if code, detail := patch(`{"setup_completed":false}`); code != http.StatusForbidden {
		t.Fatalf("reverting setup_completed on an upgraded install = %d %q, want 403", code, detail)
	}
	if code, detail := patch(`{"ui_shell_mode":"desktop"}`); code != http.StatusForbidden {
		t.Fatalf("switching to Desktop Mode while locked off = %d %q, want 403", code, detail)
	}
	if got := settingRow("desktop_locked_off"); got != "true" {
		t.Fatalf("the Desktop Mode lock must survive, desktop_locked_off = %q", got)
	}
	if code, detail := patch(`{"instance_name":"Home"}`); code != http.StatusOK {
		t.Fatalf("an ordinary setting must still save on an upgraded install = %d %q", code, detail)
	}
}

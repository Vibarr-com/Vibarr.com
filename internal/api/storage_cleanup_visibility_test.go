package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Storage Cleanup used to be shown unless switched off. An install updated from then that never saved
// the switch but has cleanup rules must still see the page: the rules keep running on schedule.
func TestStorageCleanupStaysVisibleWhenRulesExistButTheSwitchWasNeverSaved(t *testing.T) {
	srv, _, dbm, ownerCookie, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	get := func() map[string]any {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/settings", nil)
		req.AddCookie(ownerCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("settings: %d %s", rec.Code, rec.Body.String())
		}
		return out
	}
	if got := get()["module_cleanup"]; got != false {
		t.Fatalf("module_cleanup on a new install = %v, want false", got)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := dbm.Main.Exec("INSERT INTO cleanup_rules (name, enabled, dry_run, created_at, updated_at) VALUES ('Old watched', 1, 0, ?, ?)", now, now); err != nil {
		t.Fatal(err)
	}
	if got := get()["module_cleanup"]; got != true {
		t.Fatalf("module_cleanup with saved cleanup rules and no saved switch = %v, want true", got)
	}
	if _, err := dbm.Main.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'module_cleanup', 'false', ?)", now); err != nil {
		t.Fatal(err)
	}
	if got := get()["module_cleanup"]; got != false {
		t.Fatalf("a saved choice must win: module_cleanup = %v, want false", got)
	}
}

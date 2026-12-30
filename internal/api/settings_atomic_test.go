package api_test

import (
	"net/http"
	"strings"
	"testing"
)

func TestSettingsPatchCommitsTMDBKeyAndSettingsTogether(t *testing.T) {
	e := newRootsEnv(t)
	count := func(namespace, key string) int {
		t.Helper()
		var n int
		if err := e.dbm.Main.QueryRow("SELECT COUNT(*) FROM settings WHERE namespace = ? AND key = ?", namespace, key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := e.dbm.Main.Exec(`CREATE TRIGGER settings_write_fails BEFORE INSERT ON settings
		WHEN NEW.namespace = 'general' AND NEW.key = 'server_announcement'
		BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END`); err != nil {
		t.Fatal(err)
	}
	patch := map[string]any{
		"tmdb_api_key":        "0123456789abcdef0123456789abcdef",
		"server_announcement": "Movie night on Friday",
		"support_link_label":  "Help",
	}
	if code, raw := e.do(t, e.owner, "", http.MethodPatch, "/api/v1/settings", patch); code != http.StatusInternalServerError {
		t.Fatalf("patch with a failing write: %d %s", code, raw)
	}
	if n := count("metadata", "tmdb_api_key"); n != 0 {
		t.Fatal("the TMDB key was stored although the rest of the settings failed to save")
	}
	if n := count("general", "support_link_label"); n != 0 {
		t.Fatal("part of the settings patch was stored after a failure")
	}

	if _, err := e.dbm.Main.Exec("DROP TRIGGER settings_write_fails"); err != nil {
		t.Fatal(err)
	}
	if code, raw := e.do(t, e.owner, "", http.MethodPatch, "/api/v1/settings", patch); code != http.StatusOK {
		t.Fatalf("patch: %d %s", code, raw)
	}
	if count("metadata", "tmdb_api_key") != 1 || count("general", "server_announcement") != 1 || count("general", "support_link_label") != 1 {
		t.Fatal("a successful patch did not store the key and every setting")
	}
	code, raw := e.do(t, e.owner, "", http.MethodGet, "/api/v1/settings", nil)
	if code != http.StatusOK || !strings.Contains(string(raw), `"has_tmdb_api_key":true`) {
		t.Fatalf("settings after save: %d %s", code, raw)
	}
}

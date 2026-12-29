package api_test

import (
	"bytes"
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

// newSetupTestServer is like newTestServer but also returns the DB manager so tests can
// read exactly what was persisted to SQLite.
func newSetupTestServer(t *testing.T) (*db.Manager, *httptest.Server) {
	t.Helper()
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
	srv := api.NewServer(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return dbm, ts
}

func savedGeneralSettings(t *testing.T, dbm *db.Manager) map[string]any {
	t.Helper()
	rows, err := dbm.Main.Query("SELECT key, value_json FROM settings WHERE namespace = 'general'")
	if err != nil {
		t.Fatalf("query settings: %v", err)
	}
	defer rows.Close()
	out := map[string]any{}
	for rows.Next() {
		var k, raw string
		if err := rows.Scan(&k, &raw); err != nil {
			t.Fatalf("scan: %v", err)
		}
		var v any
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatalf("decode %s: %v", k, err)
		}
		out[k] = v
	}
	return out
}

func postSetup(t *testing.T, ts *httptest.Server, body string) *http.Response {
	t.Helper()
	body = strings.Replace(body, "{", `{"setup_token":"api-tests-setup-token",`, 1)
	resp, err := http.Post(ts.URL+"/api/v1/auth/setup", "application/json", bytes.NewBufferString(body))
	if err != nil {
		t.Fatalf("POST setup: %v", err)
	}
	return resp
}

func getSettingsWithCookies(t *testing.T, ts *httptest.Server, cookies []*http.Cookie) map[string]any {
	t.Helper()
	req, _ := http.NewRequest("GET", ts.URL+"/api/v1/settings", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET settings: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET settings: status %d", resp.StatusCode)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	return out
}

func TestSetupPersistsChosenWorkspaceProfile(t *testing.T) {
	dbm, ts := newSetupTestServer(t)
	resp := postSetup(t, ts, `{"username":"owner","password":"StrongPassword!1","workspace_profile":{
		"download_mode":"both","stack_mode":"standalone",
		"module_requests":false,"module_media_convert":true,
		"module_sports_creators":false,"module_web_player":false}}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d", resp.StatusCode)
	}

	saved := savedGeneralSettings(t, dbm)
	want := map[string]any{
		"download_mode":          "both",
		"stack_mode":             "vibarr",
		"module_requests":        false,
		"module_media_convert":   true,
		"module_sports_creators": false,
		"module_web_player":      false,
	}
	for k, v := range want {
		if saved[k] != v {
			t.Errorf("saved %s = %v, want %v", k, saved[k], v)
		}
	}
	if len(saved) != len(want) {
		t.Errorf("expected exactly %d saved keys, got %d: %v", len(want), len(saved), saved)
	}

	got := getSettingsWithCookies(t, ts, resp.Cookies())
	if got["download_mode_source"] != "saved" || got["torrents_enabled"] != true || got["usenet_enabled"] != true {
		t.Errorf("unexpected effective profile: %v", got)
	}
	if got["module_requests"] != false || got["module_web_player"] != false || got["module_sports_creators"] != false {
		t.Errorf("modules not reflected in GET settings: %v", got)
	}
}

func TestSetupCompanionModePersists(t *testing.T) {
	dbm, ts := newSetupTestServer(t)
	resp := postSetup(t, ts, `{"username":"owner","password":"StrongPassword!1","workspace_profile":{"download_mode":"usenet","stack_mode":" Companion "}}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d", resp.StatusCode)
	}
	saved := savedGeneralSettings(t, dbm)
	if saved["stack_mode"] != "apps_only" || saved["download_mode"] != "usenet" {
		t.Fatalf("expected legacy companion upgraded to apps_only/usenet, got %v", saved)
	}
	if _, ok := saved["module_requests"]; ok {
		t.Fatalf("omitted module flags must not be written: %v", saved)
	}
}

func TestSetupWithoutWorkspaceProfileKeepsTorrentsOff(t *testing.T) {
	dbm, ts := newSetupTestServer(t)
	resp := postSetup(t, ts, `{"username":"owner","password":"StrongPassword!1"}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d", resp.StatusCode)
	}
	if saved := savedGeneralSettings(t, dbm); len(saved) != 0 {
		t.Fatalf("default setup must not write workspace settings, got %v", saved)
	}
	got := getSettingsWithCookies(t, ts, resp.Cookies())
	if got["download_mode"] != "usenet" || got["download_mode_source"] != "default" {
		t.Errorf("expected default usenet mode, got %v / %v", got["download_mode"], got["download_mode_source"])
	}
	if got["torrents_enabled"] != false || got["usenet_enabled"] != true {
		t.Errorf("torrents must stay off by default: %v", got)
	}
	if got["stack_mode"] != "vibarr" {
		t.Errorf("expected vibarr stack, got %v", got["stack_mode"])
	}
	if got["module_queue_guard"] != true {
		t.Errorf("Queue Guard must default on for Usenet Only, got %v", got["module_queue_guard"])
	}
	for _, k := range []string{"module_requests", "module_web_player"} {
		if got[k] != true {
			t.Errorf("expected %s default true, got %v", k, got[k])
		}
	}
	for _, k := range []string{"module_media_convert", "module_sports_creators", "module_creators", "module_sports", "module_cleanup"} {
		if got[k] != false {
			t.Errorf("expected %s default false, got %v", k, got[k])
		}
	}
}

func TestSetupRejectsInvalidWorkspaceProfileWithoutCreatingOwner(t *testing.T) {
	dbm, ts := newSetupTestServer(t)
	for _, body := range []string{
		`{"username":"owner","password":"StrongPassword!1","workspace_profile":{"download_mode":"ftp"}}`,
		`{"username":"owner","password":"StrongPassword!1","workspace_profile":{"stack_mode":"cluster"}}`,
		`{"username":"owner","password":"StrongPassword!1","workspace_profile":{"module_requests":"yes"}}`,
	} {
		resp := postSetup(t, ts, body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d", body, resp.StatusCode)
		}
	}
	var owners int
	if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM users").Scan(&owners); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if owners != 0 {
		t.Fatalf("invalid profile must not create an owner, found %d users", owners)
	}
	// A valid retry must still succeed afterwards.
	resp := postSetup(t, ts, `{"username":"owner","password":"StrongPassword!1","workspace_profile":{"download_mode":"torrent"}}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on valid retry, got %d", resp.StatusCode)
	}
	if saved := savedGeneralSettings(t, dbm); saved["download_mode"] != "torrent" {
		t.Fatalf("expected torrent mode saved, got %v", saved)
	}
}

// The Setup Wizard saves the profile with PATCH right after setup authenticates the owner.
func TestSetupWizardPatchFlowPersistsWorkspaceProfile(t *testing.T) {
	dbm, ts := newSetupTestServer(t)
	resp := postSetup(t, ts, `{"username":"owner","password":"StrongPassword!1"}`)
	resp.Body.Close()
	req, _ := http.NewRequest("PATCH", ts.URL+"/api/v1/settings", bytes.NewBufferString(
		`{"download_mode":"usenet","stack_mode":"companion","module_requests":true,"module_media_convert":false,"module_sports_creators":false,"module_web_player":true}`))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range resp.Cookies() {
		req.AddCookie(c)
	}
	pr, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PATCH: %v", err)
	}
	pr.Body.Close()
	if pr.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", pr.StatusCode)
	}
	saved := savedGeneralSettings(t, dbm)
	if saved["stack_mode"] != "apps_only" || saved["module_media_convert"] != false || saved["module_sports_creators"] != false || saved["module_web_player"] != true {
		t.Fatalf("unexpected saved profile: %v", saved)
	}
}

func doOwner(t *testing.T, ts *httptest.Server, cookies []*http.Cookie, method, path, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, ts.URL+path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func seedRow(t *testing.T, dbm *db.Manager, query string, args ...any) {
	t.Helper()
	if _, err := dbm.Main.Exec(query, args...); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

func TestWorkspaceImpactDetectsActiveJobsAndGatesSave(t *testing.T) {
	dbm, ts := newSetupTestServer(t)
	resp := postSetup(t, ts, `{"username":"owner","password":"StrongPassword!1","workspace_profile":{"download_mode":"both","stack_mode":"vibarr"}}`)
	resp.Body.Close()
	ck := resp.Cookies()
	now := "2026-12-11T00:00:00Z"
	seedRow(t, dbm, "INSERT INTO download_clients (name, kind, base_url, enabled, created_at, updated_at) VALUES ('Torrent', 'vibarr_torrent', 'vibarr://torrent', 1, ?, ?)", now, now)
	seedRow(t, dbm, "INSERT INTO indexers (name, protocol, base_url, enabled, created_at, updated_at) VALUES ('tz', 'torznab', 'http://idx.invalid', 1, ?, ?)", now, now)
	seedRow(t, dbm, "INSERT INTO indexers (name, protocol, base_url, enabled, created_at, updated_at) VALUES ('nz', 'newznab', 'http://idx.invalid', 1, ?, ?)", now, now)
	seedRow(t, dbm, "INSERT INTO downloads (release_title, protocol, state, created_at, updated_at) VALUES ('Active.Torrent', 'torrent', 'downloading', ?, ?)", now, now)

	// Turning torrents off while one is running reports it.
	code, imp := doOwner(t, ts, ck, "GET", "/api/v1/settings/workspace/impact?download_mode=usenet&stack_mode=vibarr", "")
	if code != http.StatusOK || imp["active_count"] != float64(1) || imp["torrent_active"] != float64(1) || imp["requires_confirm"] != true {
		t.Fatalf("impact = %d %v", code, imp)
	}
	// Changes that keep torrents on report zero.
	code, imp = doOwner(t, ts, ck, "GET", "/api/v1/settings/workspace/impact?download_mode=torrent", "")
	if code != http.StatusOK || imp["active_count"] != float64(0) || imp["requires_confirm"] != false {
		t.Fatalf("torrent-only impact = %d %v", code, imp)
	}
	if code, _ := doOwner(t, ts, ck, "GET", "/api/v1/settings/workspace/impact?download_mode=ftp", ""); code != http.StatusBadRequest {
		t.Fatalf("bad mode must be 400, got %d", code)
	}

	// Save without confirmation is refused and changes nothing.
	code, body := doOwner(t, ts, ck, "PATCH", "/api/v1/settings", `{"download_mode":"usenet"}`)
	if code != http.StatusConflict || body["error"] != "active_operations" {
		t.Fatalf("expected 409 active_operations, got %d %v", code, body)
	}
	if saved := savedGeneralSettings(t, dbm); saved["download_mode"] != "both" {
		t.Fatalf("refused save must not change mode: %v", saved)
	}

	// Confirmed save stops the torrent, disables torrent clients/indexers and keeps Usenet indexers.
	code, body = doOwner(t, ts, ck, "PATCH", "/api/v1/settings", `{"download_mode":"usenet","confirm_stop":true}`)
	if code != http.StatusOK || body["download_mode"] != "usenet" || body["module_queue_guard"] != true {
		t.Fatalf("confirmed save = %d %v", code, body)
	}
	var cl, tz, nz, act int
	_ = dbm.Main.QueryRow("SELECT COUNT(*) FROM download_clients WHERE enabled = 1").Scan(&cl)
	_ = dbm.Main.QueryRow("SELECT COUNT(*) FROM indexers WHERE enabled = 1 AND protocol = 'torznab'").Scan(&tz)
	_ = dbm.Main.QueryRow("SELECT COUNT(*) FROM indexers WHERE enabled = 1 AND protocol = 'newznab'").Scan(&nz)
	_ = dbm.Main.QueryRow("SELECT COUNT(*) FROM downloads WHERE state = 'downloading'").Scan(&act)
	if cl != 0 || tz != 0 || nz != 1 || act != 0 {
		t.Fatalf("cutoff incomplete: clients=%d torznab=%d newznab=%d active=%d", cl, tz, nz, act)
	}
	// A torrent grab is now rejected at runtime.
	code, _ = doOwner(t, ts, ck, "POST", "/api/v1/downloads", `{"release_title":"New.Torrent.1080p","protocol":"torrent","link":"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"}`)
	if code != http.StatusConflict {
		t.Fatalf("expected torrent grab blocked (409), got %d", code)
	}
}

func TestWorkspaceSwitchWithNothingActiveSavesImmediately(t *testing.T) {
	dbm, ts := newSetupTestServer(t)
	resp := postSetup(t, ts, `{"username":"owner","password":"StrongPassword!1","workspace_profile":{"download_mode":"both"}}`)
	resp.Body.Close()
	now := "2026-12-11T00:00:00Z"
	seedRow(t, dbm, "INSERT INTO download_clients (name, kind, base_url, enabled, created_at, updated_at) VALUES ('Provider', 'vibarr_usenet', 'nntps://news.example.invalid:563', 1, ?, ?)", now, now)
	seedRow(t, dbm, "INSERT INTO indexers (name, protocol, base_url, enabled, created_at, updated_at) VALUES ('nz', 'newznab', 'http://idx.invalid', 1, ?, ?)", now, now)

	code, body := doOwner(t, ts, resp.Cookies(), "PATCH", "/api/v1/settings", `{"download_mode":"torrent","module_queue_guard":true}`)
	if code != http.StatusOK || body["download_mode"] != "torrent" || body["module_queue_guard"] != true {
		t.Fatalf("switch = %d %v", code, body)
	}
	var cl, nz int
	_ = dbm.Main.QueryRow("SELECT COUNT(*) FROM download_clients WHERE enabled = 1").Scan(&cl)
	_ = dbm.Main.QueryRow("SELECT COUNT(*) FROM indexers WHERE enabled = 1").Scan(&nz)
	if cl != 0 || nz != 0 {
		t.Fatalf("usenet clients/indexers must be disabled in torrent-only mode: clients=%d indexers=%d", cl, nz)
	}
}

func TestLegacyWorkspaceProfileUpgradesOnRead(t *testing.T) {
	dbm, ts := newSetupTestServer(t)
	resp := postSetup(t, ts, `{"username":"owner","password":"StrongPassword!1"}`)
	resp.Body.Close()
	// Values exactly as an older release stored them.
	seedRow(t, dbm, `INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general','stack_mode','"bridge"','x'), ('general','module_sports_creators','false','x'), ('general','download_mode','"both"','x')`)
	got := getSettingsWithCookies(t, ts, resp.Cookies())
	if got["stack_mode"] != "mixed" {
		t.Errorf("bridge must read back as mixed, got %v", got["stack_mode"])
	}
	if got["module_creators"] != false || got["module_sports"] != false || got["module_sports_creators"] != false {
		t.Errorf("legacy sports_creators=false must seed split flags: %v", got)
	}
	if got["module_queue_guard"] != true || got["module_cleanup"] != false {
		t.Errorf("queue guard defaults on for native protocols and cleanup defaults off: %v", got)
	}
	// New split flags serialize independently and keep the legacy combined flag in sync for old clients.
	code, body := doOwner(t, ts, resp.Cookies(), "PATCH", "/api/v1/settings", `{"module_creators":true,"module_sports":false,"module_sports_creators":true,"module_cleanup":true}`)
	if code != http.StatusOK || body["module_creators"] != true || body["module_sports"] != false || body["module_cleanup"] != true || body["module_sports_creators"] != true {
		t.Fatalf("split flags = %d %v", code, body)
	}
	if code, _ := doOwner(t, ts, resp.Cookies(), "PATCH", "/api/v1/settings", `{"module_queue_guard":"yes"}`); code != http.StatusBadRequest {
		t.Fatalf("non-boolean module flag must be 400, got %d", code)
	}
}

// Queue Guard defaults on for every native protocol choice and off only for 3rd-Party Apps Only.
func TestQueueGuardDefaultFollowsStackMode(t *testing.T) {
	cases := []struct {
		mode, stack string
		want        bool
	}{
		{"usenet", "vibarr", true},
		{"torrent", "vibarr", true},
		{"both", "vibarr", true},
		{"usenet", "mixed", true},
		{"torrent", "mixed", true},
		{"both", "apps_only", false},
		{"usenet", "apps_only", false},
	}
	for _, c := range cases {
		out := map[string]any{"download_mode": c.mode, "stack_mode": c.stack}
		api.UpgradeWorkspaceProfileForTest(out, map[string]bool{})
		if out["module_queue_guard"] != c.want {
			t.Errorf("%s/%s: module_queue_guard = %v, want %v", c.mode, c.stack, out["module_queue_guard"], c.want)
		}
		// An explicit saved choice always wins.
		saved := map[string]any{"download_mode": c.mode, "stack_mode": c.stack, "module_queue_guard": !c.want}
		api.UpgradeWorkspaceProfileForTest(saved, map[string]bool{"module_queue_guard": true})
		if saved["module_queue_guard"] != !c.want {
			t.Errorf("%s/%s: explicit choice overwritten: %v", c.mode, c.stack, saved["module_queue_guard"])
		}
	}
}

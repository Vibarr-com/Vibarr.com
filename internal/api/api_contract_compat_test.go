package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func newContractTestServer(t *testing.T) (*httptest.Server, *http.Cookie, *http.Cookie) {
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
	// An existing, empty library folder, so answers never depend on the home folder of the machine.
	for _, key := range []string{"media_dir", "staging_dir"} {
		folder := filepath.Join(dir, key)
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		value, _ := json.Marshal(folder)
		if _, err := dbm.Main.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', ?, ?, '2026-01-01T00:00:00Z')", key, string(value)); err != nil {
			t.Fatal(err)
		}
	}
	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	owner, err := authSvc.CreateOwner(context.Background(), "owner", "StrongPassword!1")
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	ownerTok, err := authSvc.CreateSession(context.Background(), owner.ID)
	if err != nil {
		t.Fatalf("CreateSession owner: %v", err)
	}
	member, err := authSvc.CreateHouseholdUser(context.Background(), auth.CreateUserInput{
		Username: "member1", Password: "MemberPass!1", Role: "member",
	})
	if err != nil {
		t.Fatalf("CreateHouseholdUser: %v", err)
	}
	memberTok, err := authSvc.CreateSession(context.Background(), member.ID)
	if err != nil {
		t.Fatalf("CreateSession member: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, &http.Cookie{Name: auth.SessionCookieName, Value: ownerTok}, &http.Cookie{Name: auth.SessionCookieName, Value: memberTok}
}

func getJSON(t *testing.T, ts *httptest.Server, path string, cookie *http.Cookie) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	if err != nil {
		t.Fatalf("NewRequest %s: %v", path, err)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	var buf []byte
	dec := json.NewDecoder(resp.Body)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		t.Fatalf("GET %s (HTTP %d): invalid JSON: %v", path, resp.StatusCode, err)
	}
	buf = raw
	return resp.StatusCode, buf
}

func TestAPIContractEmptyListEndpointsReturnArraysNeverNull(t *testing.T) {
	ts, ownerCookie, _ := newContractTestServer(t)

	// Bare array endpoints: must return JSON arrays (never null) on a fresh install.
	bareArrays := []string{
		"/api/v1/movies",
		"/api/v1/tv",
		"/api/v1/downloads",
		"/api/v1/download-clients",
		"/api/v1/indexers",
		"/api/v1/requests",
		"/api/v1/blacklist",
		"/api/v1/blocklist",
		"/api/v1/apps",
		"/api/v1/jobs",
		"/api/v1/users",
		"/api/v1/system/backups",
		"/api/v1/decision/profiles",
		"/api/v1/webhooks",
		"/api/v1/iptv/playlists",
		"/api/v1/iptv/epg",
		"/api/v1/player/iptv/channels",
		"/api/v1/system/schedules",
		"/api/v1/system/schedules/history",
		"/api/v1/cleanup/rules",
		"/api/v1/cleanup/runs",
		"/api/v1/sports-events",
		"/api/v1/channels",
		"/api/v1/auth/api-keys",
		"/api/v1/media/presets",
		"/api/v1/media/transcodes",
	}
	for _, ep := range bareArrays {
		code, raw := getJSON(t, ts, ep, ownerCookie)
		if code != http.StatusOK {
			t.Errorf("GET %s = HTTP %d (%s), want 200", ep, code, string(raw))
			continue
		}
		trimmed := strings.TrimSpace(string(raw))
		if !strings.HasPrefix(trimmed, "[") {
			t.Errorf("GET %s returned non-array JSON %q, want JSON array []", ep, trimmed)
		}
	}

	// Object-wrapped array fields: must be JSON arrays (never null) on a fresh install.
	wrappedArrays := []struct {
		path   string
		field  string
		cookie *http.Cookie
	}{
		{"/api/v1/auth/backdrops", "images", nil},
		{"/api/v1/users/invites", "invites", ownerCookie},
		{"/api/v1/auth/passkeys", "items", ownerCookie},
		{"/api/v1/system/network-ledger", "outbound_hosts", ownerCookie},
		{"/api/v1/player/library", "files", ownerCookie},
		{"/api/v1/player/continue-watching", "items", ownerCookie},
		{"/api/v1/download-clients/categories", "categories", ownerCookie},
		{"/api/v1/dashboard/summary", "recent_events", ownerCookie},
		{"/api/v1/system/doctor", "checks", ownerCookie},
		{"/api/v1/player/iptv/groups", "groups", ownerCookie},
		{"/api/v1/activity/history", "items", ownerCookie},
		{"/api/v1/activity/history/types", "types", ownerCookie},
		{"/api/v1/calendar", "items", ownerCookie},
		{"/api/v1/system/logs", "items", ownerCookie},
		{"/api/v1/apps/queue", "app_items", ownerCookie},
		{"/api/v1/apps/queue", "client_items", ownerCookie},
		{"/api/v1/apps/queue", "errors", ownerCookie},
		{"/api/v1/media/library-browse", "folders", ownerCookie},
		{"/api/v1/media/library-browse", "files", ownerCookie},
		{"/api/v1/media/library-browse", "breadcrumbs", ownerCookie},
	}
	for _, tc := range wrappedArrays {
		code, raw := getJSON(t, ts, tc.path, tc.cookie)
		if code != http.StatusOK {
			t.Errorf("GET %s = HTTP %d (%s), want 200", tc.path, code, string(raw))
			continue
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Errorf("GET %s: expected JSON object, got %s", tc.path, string(raw))
			continue
		}
		fieldRaw, exists := obj[tc.field]
		if !exists {
			t.Errorf("GET %s missing required array field %q (got keys in %s)", tc.path, tc.field, string(raw))
			continue
		}
		trimmed := strings.TrimSpace(string(fieldRaw))
		if !strings.HasPrefix(trimmed, "[") {
			t.Errorf("GET %s field %q = %q, want JSON array [] (never null)", tc.path, tc.field, trimmed)
		}
	}
}

func TestAPIContractCoreObjectSchemasStayStable(t *testing.T) {
	ts, ownerCookie, memberCookie := newContractTestServer(t)

	// /api/v1/health
	code, raw := getJSON(t, ts, "/api/v1/health", nil)
	if code != http.StatusOK {
		t.Fatalf("health = %d", code)
	}
	var health map[string]string
	if err := json.Unmarshal(raw, &health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if health["app"] != "Vibarr" || health["status"] != "ok" || health["version"] == "" {
		t.Fatalf("unexpected health payload: %+v", health)
	}

	// /api/v1/version
	code, raw = getJSON(t, ts, "/api/v1/version", nil)
	if code != http.StatusOK {
		t.Fatalf("version = %d", code)
	}
	var ver map[string]string
	if err := json.Unmarshal(raw, &ver); err != nil || ver["version"] == "" {
		t.Fatalf("unexpected version payload: %s", string(raw))
	}

	// /api/v1/auth/status
	code, raw = getJSON(t, ts, "/api/v1/auth/status", ownerCookie)
	if code != http.StatusOK {
		t.Fatalf("auth/status = %d", code)
	}
	var authStatus map[string]any
	if err := json.Unmarshal(raw, &authStatus); err != nil {
		t.Fatalf("decode auth/status: %v", err)
	}
	for _, k := range []string{"setup_required", "authenticated", "user", "auth_mode", "bypass_active", "proxy_auth_active", "dev_reset_enabled"} {
		if _, ok := authStatus[k]; !ok {
			t.Errorf("auth/status missing stable key %q", k)
		}
	}

	// /api/v1/settings (owner vs member least-privilege contract)
	code, raw = getJSON(t, ts, "/api/v1/settings", ownerCookie)
	if code != http.StatusOK {
		t.Fatalf("owner settings = %d", code)
	}
	var ownerSet map[string]any
	if err := json.Unmarshal(raw, &ownerSet); err != nil {
		t.Fatalf("decode owner settings: %v", err)
	}
	for _, k := range []string{
		"instance_name", "auth_mode", "download_mode", "stack_mode", "downloader_mode",
		"staging_dir", "media_dir", "remote_path_maps", "module_requests",
		"module_media_convert", "module_web_player", "module_iptv", "module_cleanup",
	} {
		if _, ok := ownerSet[k]; !ok {
			t.Errorf("owner /api/v1/settings missing stable key %q", k)
		}
	}

	code, raw = getJSON(t, ts, "/api/v1/settings", memberCookie)
	if code != http.StatusOK {
		t.Fatalf("member settings = %d", code)
	}
	var memberSet map[string]any
	if err := json.Unmarshal(raw, &memberSet); err != nil {
		t.Fatalf("decode member settings: %v", err)
	}
	for _, forbidden := range []string{"staging_dir", "media_dir", "auth_mode", "remote_path_maps", "has_tmdb_api_key"} {
		if _, leaked := memberSet[forbidden]; leaked {
			t.Errorf("member /api/v1/settings leaked owner-only key %q", forbidden)
		}
	}

	// /api/v1/dashboard/summary
	code, raw = getJSON(t, ts, "/api/v1/dashboard/summary", ownerCookie)
	if code != http.StatusOK {
		t.Fatalf("dashboard/summary = %d", code)
	}
	var dash map[string]any
	if err := json.Unmarshal(raw, &dash); err != nil {
		t.Fatalf("decode dashboard/summary: %v", err)
	}
	for _, k := range []string{"version", "role", "generated_at", "library", "upcoming", "requests", "recent_events"} {
		if _, ok := dash[k]; !ok {
			t.Errorf("dashboard/summary missing stable key %q", k)
		}
	}
}

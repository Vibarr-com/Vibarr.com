package api_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/jobs"
)

type opsRoutesTestEnv struct {
	srv         *api.Server
	dbm         *db.Manager
	configDir   string
	mirrorDir   string
	ownerCookie *http.Cookie
	memberCook  *http.Cookie
	kidCookie   *http.Cookie
	ownerAPIKey string
}

func setupOpsRoutesServer(t *testing.T) opsRoutesTestEnv {
	t.Helper()
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	mirrorDir := filepath.Join(root, "offdisk_mirror")
	for _, d := range []string{configDir, mirrorDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	cfg := &config.Config{Host: "127.0.0.1", Port: 9705, ConfigDir: configDir}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	bus := events.NewBus(dbm)
	queue := jobs.NewQueue(dbm)
	srv := api.NewServer(cfg, dbm, authSvc, bus, queue)
	srv.SetBackupKDF(backup.KDFParams{Time: 1, MemoryKiB: 8 * 1024, Threads: 1, ChunkSize: 64 * 1024})

	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner", "ownerpass123")
	if err != nil {
		t.Fatal(err)
	}
	ownerTok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, rawAdminKey, err := authSvc.CreateAPIKey(ctx, owner.ID, "owner-admin-key", []string{auth.ScopeAdmin})
	if err != nil {
		t.Fatal(err)
	}

	member, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:    "member",
		Password:    "memberpass123",
		Role:        "member",
		WeeklyQuota: 5,
		MaxRating:   "PG-13",
	})
	if err != nil {
		t.Fatal(err)
	}
	memberTok, err := authSvc.CreateSession(ctx, member.ID)
	if err != nil {
		t.Fatal(err)
	}

	kid, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:    "kid",
		Password:    "kidpassword123",
		Role:        "kid",
		WeeklyQuota: 2,
		MaxRating:   "G",
	})
	if err != nil {
		t.Fatal(err)
	}
	kidTok, err := authSvc.CreateSession(ctx, kid.ID)
	if err != nil {
		t.Fatal(err)
	}

	return opsRoutesTestEnv{
		srv:         srv,
		dbm:         dbm,
		configDir:   configDir,
		mirrorDir:   mirrorDir,
		ownerCookie: &http.Cookie{Name: auth.SessionCookieName, Value: ownerTok},
		memberCook:  &http.Cookie{Name: auth.SessionCookieName, Value: memberTok},
		kidCookie:   &http.Cookie{Name: auth.SessionCookieName, Value: kidTok},
		ownerAPIKey: rawAdminKey,
	}
}

func (e opsRoutesTestEnv) doReq(t *testing.T, method, path string, body any, cookie *http.Cookie, apiKey string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if apiKey != "" {
		req.Header.Set("X-Api-Key", apiKey)
	}
	rr := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rr, req)
	return rr
}

func TestOpsRoleAndSessionAccessMatrix(t *testing.T) {
	env := setupOpsRoutesServer(t)

	routes := []struct {
		method      string
		path        string
		body        any
		sessionOnly bool
	}{
		{http.MethodGet, "/api/v1/downloads/cinema-priority", nil, false},
		{http.MethodPut, "/api/v1/downloads/cinema-priority", map[string]any{"enabled": false}, false},
		{http.MethodPost, "/api/v1/media/gpus/benchmark", map[string]any{"encoder": "invalid_enc"}, false},
		{http.MethodGet, "/api/v1/indexers/leaderboard", nil, false},
		{http.MethodGet, "/api/v1/backups/mirror", nil, true},
		{http.MethodPut, "/api/v1/backups/mirror", map[string]any{"enabled": false}, true},
		{http.MethodPost, "/api/v1/backups/mirror/run", map[string]any{}, true},
		{http.MethodGet, "/api/v1/diagnostics/support-bundle/preview", nil, true},
		{http.MethodPost, "/api/v1/diagnostics/support-bundle", map[string]any{}, true},
	}

	for _, rt := range routes {
		// 1. Anonymous -> 401 Unauthorized
		if rr := env.doReq(t, rt.method, rt.path, rt.body, nil, ""); rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s anonymous = %d, want 401", rt.method, rt.path, rr.Code)
		}
		// 2. Kid -> 403 Forbidden
		if rr := env.doReq(t, rt.method, rt.path, rt.body, env.kidCookie, ""); rr.Code != http.StatusForbidden {
			t.Fatalf("%s %s kid = %d, want 403", rt.method, rt.path, rr.Code)
		}
		// 3. Member -> 403 Forbidden
		if rr := env.doReq(t, rt.method, rt.path, rt.body, env.memberCook, ""); rr.Code != http.StatusForbidden {
			t.Fatalf("%s %s member = %d, want 403", rt.method, rt.path, rr.Code)
		}
		// 4. Owner API key (with ScopeAdmin): refused with 403 on interactive-session-only endpoints!
		rrKey := env.doReq(t, rt.method, rt.path, rt.body, nil, env.ownerAPIKey)
		if rt.sessionOnly {
			if rrKey.Code != http.StatusForbidden {
				t.Fatalf("%s %s owner API key = %d, want 403 (interactive session required)", rt.method, rt.path, rrKey.Code)
			}
		} else if rrKey.Code == http.StatusUnauthorized || rrKey.Code == http.StatusForbidden {
			t.Fatalf("%s %s owner admin API key unexpectedly denied with %d: %s", rt.method, rt.path, rrKey.Code, rrKey.Body.String())
		}
	}
}

func TestOpsEndpointsEndToEnd(t *testing.T) {
	env := setupOpsRoutesServer(t)
	ctx := context.Background()

	// 1. Cinema Priority GET & PUT
	rr := env.doReq(t, http.MethodPut, "/api/v1/downloads/cinema-priority", map[string]any{
		"enabled":              true,
		"stream_download_kbps": 3072,
		"stream_upload_kbps":   768,
		"cooldown_seconds":     60,
		"quiet_hours_enabled":  true,
		"quiet_start_hour":     22,
		"quiet_end_hour":       6,
		"quiet_download_kbps":  8192,
		"quiet_upload_kbps":    2048,
	}, env.ownerCookie, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT cinema-priority = %d: %s", rr.Code, rr.Body.String())
	}

	rr = env.doReq(t, http.MethodGet, "/api/v1/downloads/cinema-priority", nil, env.ownerCookie, "")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"stream_download_kbps":3072`) {
		t.Fatalf("GET cinema-priority = %d: %s", rr.Code, rr.Body.String())
	}

	// 2. Indexer Leaderboard GET (plant secret API key & URL and assert zero leak)
	canaryIdxKey := "CANARY_API_LEADERBOARD_SECRET_777"
	var idxID int64
	if err := env.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			"INSERT INTO indexers (name, protocol, base_url, api_key, enabled, created_at, updated_at) VALUES ('TopIdx', 'newznab', 'https://private-idx.example.test/api', ?, 1, '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z') RETURNING id",
			env.dbm.EncryptSecret("indexers.api_key", canaryIdxKey),
		).Scan(&idxID)
	}); err != nil {
		t.Fatal(err)
	}
	_ = indexers.RecordGrab(ctx, env.dbm, idxID)
	_ = indexers.RecordImportOutcome(ctx, env.dbm, idxID, true)

	rr = env.doReq(t, http.MethodGet, "/api/v1/indexers/leaderboard?days=14", nil, env.ownerCookie, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("GET leaderboard = %d: %s", rr.Code, rr.Body.String())
	}
	lbBody := rr.Body.String()
	for _, secret := range []string{canaryIdxKey, "private-idx.example.test", "api_key", "base_url"} {
		if strings.Contains(lbBody, secret) {
			t.Fatalf("leaderboard response leaked %q: %s", secret, lbBody)
		}
	}
	if !strings.Contains(lbBody, `"win_rate_pct":100`) {
		t.Fatalf("expected 100%% win rate in leaderboard: %s", lbBody)
	}

	// 3. Encrypted Backup Mirror PUT (reject configDir overlap, accept external mirrorDir) + POST /run
	rrBad := env.doReq(t, http.MethodPut, "/api/v1/backups/mirror", map[string]any{
		"enabled":    true,
		"target_dir": filepath.Join(env.configDir, "inside_config"),
		"keep_last":  3,
		"passphrase": "mirror-canary-passphrase-2026",
	}, env.ownerCookie, "")
	if rrBad.Code != http.StatusBadRequest {
		t.Fatalf("PUT overlapping mirror target = %d, want 400: %s", rrBad.Code, rrBad.Body.String())
	}

	canaryMirrorPass := "CANARY_MIRROR_PASS_2026_SECURE"
	rr = env.doReq(t, http.MethodPut, "/api/v1/backups/mirror", map[string]any{
		"enabled":            true,
		"target_dir":         env.mirrorDir,
		"keep_last":          3,
		"passphrase":         canaryMirrorPass,
		"passphrase_confirm": canaryMirrorPass,
	}, env.ownerCookie, "")
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), canaryMirrorPass) {
		t.Fatalf("PUT valid mirror = %d (body must not echo passphrase): %s", rr.Code, rr.Body.String())
	}

	rr = env.doReq(t, http.MethodPost, "/api/v1/backups/mirror/run", map[string]any{}, env.ownerCookie, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("POST mirror/run = %d: %s", rr.Code, rr.Body.String())
	}

	// 4. Support Bundle GET /preview and POST download (verify zero secrets in both!)
	rr = env.doReq(t, http.MethodGet, "/api/v1/diagnostics/support-bundle/preview", nil, env.ownerCookie, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("GET support-bundle/preview = %d: %s", rr.Code, rr.Body.String())
	}
	for _, secret := range []string{canaryIdxKey, canaryMirrorPass, "private-idx.example.test"} {
		if strings.Contains(rr.Body.String(), secret) {
			t.Fatalf("support bundle preview leaked %q", secret)
		}
	}

	rrZip := env.doReq(t, http.MethodPost, "/api/v1/diagnostics/support-bundle", map[string]any{}, env.ownerCookie, "")
	if rrZip.Code != http.StatusOK {
		t.Fatalf("POST support-bundle = %d: %s", rrZip.Code, rrZip.Body.String())
	}
	if ct := rrZip.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("Content-Type = %q, want application/zip", ct)
	}
	if err := diagnostics.VerifySupportBundleZip(rrZip.Body.Bytes(), []string{
		canaryIdxKey, canaryMirrorPass, "private-idx.example.test",
	}); err != nil {
		t.Fatalf("VerifySupportBundleZip on HTTP response failed: %v", err)
	}
}

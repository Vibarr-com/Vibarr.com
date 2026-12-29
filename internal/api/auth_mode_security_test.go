package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestAuthModeConfirmationAndNoAuthEnforcement(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	h := srv.Handler()
	ctx := context.Background()

	owner, err := authSvc.CreateOwner(ctx, "owner", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	ownerCookie := &http.Cookie{Name: auth.SessionCookieName, Value: tok}

	do := func(method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:9705"+path, bytes.NewBufferString(body))
		req.RemoteAddr = "203.0.113.55:44321"
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Lowercase or missing UNDERSTAND must be rejected for both local_bypass and no_auth.
	for _, body := range []string{
		`{"auth_mode":"local_bypass"}`,
		`{"auth_mode":"local_bypass","auth_mode_confirm":"understand"}`,
		`{"auth_mode":"no_auth"}`,
		`{"auth_mode":"no_auth","auth_mode_confirm":"Understand"}`,
	} {
		rec := do(http.MethodPatch, "/api/v1/settings", body, ownerCookie)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("PATCH %s = %d, want 400", body, rec.Code)
		}
	}

	// 2. Enable household member requests first, then switch to no_auth with exact UNDERSTAND.
	if rec := do(http.MethodPatch, "/api/v1/settings", `{"hosting_mode":"household","requests_for_members":true}`, ownerCookie); rec.Code != http.StatusOK {
		t.Fatalf("enable household: %d %s", rec.Code, rec.Body.String())
	}
	rec := do(http.MethodPatch, "/api/v1/settings", `{"auth_mode":"no_auth","auth_mode_confirm":"UNDERSTAND"}`, ownerCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable no_auth: %d %s", rec.Code, rec.Body.String())
	}
	var updated map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated["auth_mode"] != "no_auth" || updated["requests_for_members"] != false || updated["hosting_mode"] != "personal" {
		t.Fatalf("no_auth must force personal & disable requests_for_members, got: %v", updated)
	}

	// 3. Unauthenticated request now resolves to Owner with AuthMethod=no_auth.
	meRec := do(http.MethodGet, "/api/v1/auth/me", "", nil)
	if meRec.Code != http.StatusOK {
		t.Fatalf("no_auth /auth/me = %d %s", meRec.Code, meRec.Body.String())
	}
	var me map[string]any
	_ = json.Unmarshal(meRec.Body.Bytes(), &me)
	if me["role"] != "owner" || me["auth_method"] != "no_auth" {
		t.Fatalf("expected owner/no_auth identity, got %v", me)
	}

	// 4. External accounts, invites, and re-enabling member requests are blocked while no_auth is active.
	if r := do(http.MethodPost, "/api/v1/users", `{"username":"friend","password":"Password123!","role":"member"}`, nil); r.Code != http.StatusBadRequest {
		t.Fatalf("create user under no_auth = %d, want 400", r.Code)
	}
	if r := do(http.MethodPost, "/api/v1/users/invites", `{"label":"friend","role":"member"}`, nil); r.Code != http.StatusBadRequest {
		t.Fatalf("create invite under no_auth = %d, want 400", r.Code)
	}
	if r := do(http.MethodPost, "/api/v1/auth/invite/accept", `{"code":"abc","username":"friend","password":"Password123!"}`, nil); r.Code != http.StatusForbidden {
		t.Fatalf("accept invite under no_auth = %d, want 403", r.Code)
	}
	if r := do(http.MethodPatch, "/api/v1/settings", `{"requests_for_members":true}`, nil); r.Code != http.StatusBadRequest {
		t.Fatalf("enable requests_for_members under no_auth = %d, want 400", r.Code)
	}
	if r := do(http.MethodPatch, "/api/v1/settings", `{"hosting_mode":"household"}`, nil); r.Code != http.StatusBadRequest {
		t.Fatalf("enable household under no_auth = %d, want 400", r.Code)
	}
	// Device pairing & revocation must also be blocked under no_auth so temporary no_auth cannot mint persistent tokens.
	if r := do(http.MethodPost, "/api/v1/connect/qr", `{}`, nil); r.Code != http.StatusForbidden {
		t.Fatalf("connect qr under no_auth = %d, want 403", r.Code)
	}
	if r := do(http.MethodPost, "/api/v1/connect/quick-code/approve", `{"code":"ABCD12"}`, nil); r.Code != http.StatusForbidden {
		t.Fatalf("connect quick approve under no_auth = %d, want 403", r.Code)
	}
	if r := do(http.MethodDelete, "/api/v1/connect/devices/1", "", nil); r.Code != http.StatusForbidden {
		t.Fatalf("connect revoke under no_auth = %d, want 403", r.Code)
	}
	// Encrypted backup export, verify, and restore must also be blocked under no_auth.
	if r := do(http.MethodPost, "/api/v1/system/backups/export", `{"passphrase":"correct horse battery staple"}`, nil); r.Code != http.StatusForbidden {
		t.Fatalf("backup export under no_auth = %d, want 403", r.Code)
	}
	if r := do(http.MethodPost, "/api/v1/system/backups/export-link", `{"passphrase":"correct horse battery staple"}`, nil); r.Code != http.StatusForbidden {
		t.Fatalf("backup export-link under no_auth = %d, want 403", r.Code)
	}
	if r := do(http.MethodPost, "/api/v1/system/backups/verify", "", nil); r.Code != http.StatusForbidden {
		t.Fatalf("backup verify under no_auth = %d, want 403", r.Code)
	}
	if r := do(http.MethodPost, "/api/v1/system/backups/restore", "", nil); r.Code != http.StatusForbidden {
		t.Fatalf("backup restore under no_auth = %d, want 403", r.Code)
	}

	// 5. Switching back to login immediately requires authentication again.
	if r := do(http.MethodPatch, "/api/v1/settings", `{"auth_mode":"login"}`, nil); r.Code != http.StatusOK {
		t.Fatalf("switch back to login = %d %s", r.Code, r.Body.String())
	}
	if r := do(http.MethodGet, "/api/v1/auth/me", "", nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("after reverting to login, unauthenticated /auth/me = %d, want 401", r.Code)
	}
}

func TestDNSRebindingBlockedForSetupBypassAndNoAuth(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	h := srv.Handler()

	// 1. First-run setup from LAN with untrusted DNS-rebinding Host must require Setup Token.
	stReq := httptest.NewRequest(http.MethodGet, "http://rebind.evil.test:9705/api/v1/auth/status", nil)
	stReq.RemoteAddr = "192.168.1.20:51234"
	stRec := httptest.NewRecorder()
	h.ServeHTTP(stRec, stReq)
	var st map[string]any
	_ = json.Unmarshal(stRec.Body.Bytes(), &st)
	if st["setup_token_required"] != true {
		t.Fatalf("rebound Host must require setup token, got: %v", st)
	}

	setupReq := httptest.NewRequest(http.MethodPost, "http://rebind.evil.test:9705/api/v1/auth/setup", bytes.NewBufferString(`{"username":"owner","password":"StrongPass123!"}`))
	setupReq.RemoteAddr = "192.168.1.20:51234"
	setupReq.Header.Set("Content-Type", "application/json")
	setupRec := httptest.NewRecorder()
	h.ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusForbidden {
		t.Fatalf("setup with rebound Host = %d %s, want 403", setupRec.Code, setupRec.Body.String())
	}

	// A direct home-network visit with the token completes setup.
	goodSetup := httptest.NewRequest(http.MethodPost, "http://192.168.1.10:9705/api/v1/auth/setup", bytes.NewBufferString(`{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPass123!"}`))
	goodSetup.RemoteAddr = "192.168.1.20:51234"
	goodSetup.Header.Set("Content-Type", "application/json")
	goodRec := httptest.NewRecorder()
	h.ServeHTTP(goodRec, goodSetup)
	if goodRec.Code != http.StatusCreated {
		t.Fatalf("direct LAN setup = %d %s, want 201", goodRec.Code, goodRec.Body.String())
	}

	// 2. Under local_bypass, untrusted rebound Host is rejected (401); local Host works (200).
	srv.setAuthMode("local_bypass")
	rebindBypass := httptest.NewRequest(http.MethodGet, "http://rebind.evil.test:9705/api/v1/auth/me", nil)
	rebindBypass.RemoteAddr = "192.168.1.20:51234"
	rbRec := httptest.NewRecorder()
	h.ServeHTTP(rbRec, rebindBypass)
	if rbRec.Code != http.StatusUnauthorized {
		t.Fatalf("local_bypass with rebound Host = %d, want 401", rbRec.Code)
	}
	okBypass := httptest.NewRequest(http.MethodGet, "http://192.168.1.10:9705/api/v1/auth/me", nil)
	okBypass.RemoteAddr = "192.168.1.20:51234"
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okBypass)
	if okRec.Code != http.StatusOK {
		t.Fatalf("local_bypass with LAN Host = %d, want 200", okRec.Code)
	}

	// 3. Under no_auth, untrusted rebound Host is rejected (401) from both LAN AND loopback; local Host works (200).
	srv.setAuthMode("no_auth")
	for _, peer := range []string{"192.168.1.20:51234", "127.0.0.1:51234"} {
		rebindNoAuth := httptest.NewRequest(http.MethodGet, "http://rebind.evil.test:9705/api/v1/auth/me", nil)
		rebindNoAuth.RemoteAddr = peer
		rnRec := httptest.NewRecorder()
		h.ServeHTTP(rnRec, rebindNoAuth)
		if rnRec.Code != http.StatusUnauthorized {
			t.Fatalf("no_auth with rebound Host from %s = %d, want 401", peer, rnRec.Code)
		}
	}
	okNoAuth := httptest.NewRequest(http.MethodGet, "http://vibarr.local:9705/api/v1/auth/me", nil)
	okNoAuth.RemoteAddr = "192.168.1.20:51234"
	onRec := httptest.NewRecorder()
	h.ServeHTTP(onRec, okNoAuth)
	if onRec.Code != http.StatusOK {
		t.Fatalf("no_auth with .local Host = %d, want 200", onRec.Code)
	}
}

func TestLocalBypassPrivilegeBoundaries(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	h := srv.Handler()
	if _, err := authSvc.CreateOwner(context.Background(), "owner", "StrongPass123!"); err != nil {
		t.Fatal(err)
	}
	srv.setAuthMode("local_bypass")

	callLAN := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://192.168.1.10:9705"+path, bytes.NewBufferString(body))
		req.RemoteAddr = "192.168.1.44:54321"
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// local_bypass must NOT mint permanent remote API keys.
	if rec := callLAN(http.MethodPost, "/api/v1/auth/api-keys", `{"name":"stolen","scopes":["admin"]}`); rec.Code != http.StatusForbidden {
		t.Fatalf("local_bypass create api-key = %d %s, want 403", rec.Code, rec.Body.String())
	}
	// local_bypass must NOT escalate to no_auth.
	if rec := callLAN(http.MethodPatch, "/api/v1/settings", `{"auth_mode":"no_auth","auth_mode_confirm":"UNDERSTAND"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("local_bypass switch to no_auth = %d %s, want 403", rec.Code, rec.Body.String())
	}
	// local_bypass must NOT create another owner account.
	if rec := callLAN(http.MethodPost, "/api/v1/users", `{"username":"evilowner","password":"StrongPass123!","role":"owner"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("local_bypass create owner = %d %s, want 403", rec.Code, rec.Body.String())
	}
	// local_bypass must NOT export or restore encrypted backups.
	if rec := callLAN(http.MethodPost, "/api/v1/system/backups/export", `{"passphrase":"correct horse battery staple"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("local_bypass backup export = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if rec := callLAN(http.MethodPost, "/api/v1/system/backups/export-link", `{"passphrase":"correct horse battery staple"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("local_bypass backup export-link = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if rec := callLAN(http.MethodPost, "/api/v1/system/backups/restore", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("local_bypass backup restore = %d %s, want 403", rec.Code, rec.Body.String())
	}
	// local_bypass must NOT create exchange passes, connect peers, or approve mutual offers.
	if rec := callLAN(http.MethodPost, "/api/v1/exchange/passes", `{"label":"x"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("local_bypass exchange create pass = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if rec := callLAN(http.MethodPost, "/api/v1/exchange/connect", `{"pass_code":"vbrx1.abc"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("local_bypass exchange connect = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if rec := callLAN(http.MethodPost, "/api/v1/exchange/peers/1/approve-mutual", `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("local_bypass exchange approve-mutual = %d %s, want 403", rec.Code, rec.Body.String())
	}
}

func TestCreateUserHonorsCanStreamOnDemand(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	h := srv.Handler()
	ctx := context.Background()

	owner, err := authSvc.CreateOwner(ctx, "owner", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	ownerCookie := &http.Cookie{Name: auth.SessionCookieName, Value: tok}

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9705/api/v1/users", bytes.NewBufferString(`{"username":"streamer","password":"StrongPass123!","role":"member","can_stream_ondemand":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(ownerCookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create user with can_stream_ondemand=true = %d %s, want 201", rec.Code, rec.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created["can_stream_ondemand"] != true {
		t.Fatalf("expected can_stream_ondemand=true on created user, got: %v", created)
	}
}

func TestDirectLANLoginImmuneToRemoteUsernameLockout(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	h := srv.Handler()
	if _, err := authSvc.CreateOwner(context.Background(), "owner", "StrongPass123!"); err != nil {
		t.Fatal(err)
	}

	// Simulate remote attacker pool exhausting the cross-IP username bucket (userMaxFailures = 20).
	for i := 0; i < 21; i++ {
		srv.loginRL.RecordFailure("203.0.113."+string(rune('1'+(i%9))), "owner")
	}

	// Remote IP trying to log in as owner is now blocked with 429.
	remReq := httptest.NewRequest(http.MethodPost, "http://192.168.1.10:9705/api/v1/auth/login", bytes.NewBufferString(`{"username":"owner","password":"StrongPass123!"}`))
	remReq.RemoteAddr = "198.51.100.77:51234"
	remReq.Header.Set("Content-Type", "application/json")
	remRec := httptest.NewRecorder()
	h.ServeHTTP(remRec, remReq)
	if remRec.Code != http.StatusTooManyRequests {
		t.Fatalf("remote login under username lockout = %d, want 429", remRec.Code)
	}

	// Direct LAN owner login MUST still succeed (200) and not be DoS-locked by remote traffic.
	lanReq := httptest.NewRequest(http.MethodPost, "http://192.168.1.10:9705/api/v1/auth/login", bytes.NewBufferString(`{"username":"owner","password":"StrongPass123!"}`))
	lanReq.RemoteAddr = "192.168.1.25:51234"
	lanReq.Header.Set("Content-Type", "application/json")
	lanRec := httptest.NewRecorder()
	h.ServeHTTP(lanRec, lanReq)
	if lanRec.Code != http.StatusOK {
		t.Fatalf("direct LAN owner login must bypass remote username lockout, got %d %s", lanRec.Code, lanRec.Body.String())
	}
}

func TestLANCIDRsAllowlistAndRateLimitKeyCap(t *testing.T) {
	t.Setenv("VIBARR_LAN_CIDRS", "192.168.100.0/24")
	rAllow := httptest.NewRequest(http.MethodGet, "/", nil)
	rAllow.RemoteAddr = "192.168.100.12:40000"
	if !isDirectLocalLAN(rAllow) {
		t.Fatal("expected peer inside VIBARR_LAN_CIDRS to be accepted as direct LAN")
	}
	rDeny := httptest.NewRequest(http.MethodGet, "/", nil)
	rDeny.RemoteAddr = "10.0.2.100:40000"
	if isDirectLocalLAN(rDeny) {
		t.Fatal("expected peer outside VIBARR_LAN_CIDRS to be rejected as direct LAN")
	}
	rLoop := httptest.NewRequest(http.MethodGet, "/", nil)
	rLoop.RemoteAddr = "127.0.0.1:40000"
	if isDirectLocalLAN(rLoop) {
		t.Fatal("expected loopback outside VIBARR_LAN_CIDRS to be rejected when allowlist is set")
	}

	// Long usernames must be hashed to a bounded key length.
	longUser := strings.Repeat("a", 4096)
	k := normalizeRLUser(longUser)
	if len(k) > 64 || !strings.HasPrefix(k, "sha256:") {
		t.Fatalf("expected bounded hashed rate-limit key for long username, got len=%d (%q)", len(k), k)
	}
}

func TestSettingsPathSafetyBlocksSystemAndProtectedOverlap(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	h := srv.Handler()
	owner, err := authSvc.CreateOwner(context.Background(), "owner", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := authSvc.CreateSession(context.Background(), owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: auth.SessionCookieName, Value: tok}

	patch := func(payload map[string]any) int {
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPatch, "http://127.0.0.1:9705/api/v1/settings", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	// System paths and filesystem root must be rejected (400).
	for _, bad := range []map[string]any{
		{"media_dir": "/"},
		{"media_dir": "/etc"},
		{"staging_dir": "/proc/self"},
	} {
		if code := patch(bad); code != http.StatusBadRequest {
			t.Fatalf("PATCH %v = %d, want 400", bad, code)
		}
	}

	// Config-dir and media/staging overlaps must be rejected (409 Conflict).
	dataRoot := t.TempDir()
	for _, overlap := range []map[string]any{
		{"media_dir": filepath.Join(dir, "media")},
		{"staging_dir": filepath.Join(dir, "staging")},
		{"media_dir": dataRoot, "staging_dir": filepath.Join(dataRoot, "staging")},
	} {
		if code := patch(overlap); code != http.StatusConflict {
			t.Fatalf("PATCH %v = %d, want 409", overlap, code)
		}
	}

	// Disjoint valid paths succeed.
	if code := patch(map[string]any{
		"media_dir":   filepath.Join(dataRoot, "media"),
		"staging_dir": filepath.Join(dataRoot, "staging"),
	}); code != http.StatusOK {
		t.Fatalf("disjoint media_dir and staging_dir = %d, want 200", code)
	}
}

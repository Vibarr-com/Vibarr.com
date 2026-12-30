package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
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

func newInternalTestServer(t *testing.T) *Server {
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
	return NewServer(cfg, dbm, auth.NewService(dbm, 24), events.NewBus(dbm), jobs.NewQueue(dbm))
}

func TestHostingClientIPAndTrustedProxies(t *testing.T) {
	hs := newHostingState("", "")

	// Default trusted_proxies should be narrow loopback only (no broad RFC1918 spoofing by default)
	defCfg := hs.getConfig()
	if len(defCfg.TrustedProxies) != 2 || defCfg.TrustedProxies[0] != "127.0.0.1/32" {
		t.Fatalf("expected narrow loopback default trusted_proxies, got %v", defCfg.TrustedProxies)
	}

	// 1. Untrusted public peer spoofing X-Forwarded-For must be ignored
	r1 := httptest.NewRequest("GET", "/api/v1/health", nil)
	r1.RemoteAddr = "198.51.100.20:54321"
	r1.Header.Set("X-Forwarded-For", "127.0.0.1")
	r1.Header.Set("X-Forwarded-Proto", "https")
	if got := hs.clientIP(r1).String(); got != "198.51.100.20" {
		t.Fatalf("untrusted peer spoofed clientIP: got %q, want 198.51.100.20", got)
	}
	if hs.shouldUseSecureCookie(r1, false) {
		t.Fatal("untrusted peer must not trigger auto-Secure cookie via X-Forwarded-Proto")
	}

	// 2. Trusted Docker proxy (explicitly added) with spoofed leftmost XFF entry -> walks from right, picks real client IP
	cfg := DefaultHostingConfig()
	cfg.TrustedProxies = []string{"127.0.0.1/32", "172.18.0.0/16"}
	if err := hs.apply(cfg); err != nil {
		t.Fatalf("apply docker proxy CIDR failed: %v", err)
	}
	r2 := httptest.NewRequest("GET", "/api/v1/health", nil)
	r2.RemoteAddr = "172.18.0.5:41234"
	r2.Header.Set("X-Forwarded-For", "127.0.0.1, 203.0.113.45, 172.18.0.2")
	r2.Header.Set("X-Forwarded-Proto", "https")
	if got := hs.clientIP(r2).String(); got != "203.0.113.45" {
		t.Fatalf("trusted peer XFF right-walk failed: got %q, want 203.0.113.45", got)
	}
	if !hs.shouldUseSecureCookie(r2, false) {
		t.Fatal("expected trusted HTTPS proxy to enable Secure cookie automatically")
	}

	// 3. Trusted origin validation rejects bare hostnames without scheme
	cfg.TrustedOrigins = []string{"vibarr.example.com"}
	if err := hs.apply(cfg); err == nil {
		t.Fatal("expected bare hostname trusted origin without scheme to fail validation")
	}
	cfg.TrustedOrigins = []string{"https://vibarr.example.com"}
	if err := hs.apply(cfg); err != nil {
		t.Fatalf("valid trusted origin failed: %v", err)
	}

	// 4. Reverse proxy snippet includes SSE no-buffering and auth-header stripping for Nginx
	fn, content := GenerateProxySnippet("nginx", cfg, "media.home.arpa", 9705)
	if fn != "nginx-vibarr.conf" || !strings.Contains(content, "proxy_buffering off;") || !strings.Contains(content, `proxy_set_header Remote-User "";`) {
		t.Fatalf("unexpected nginx snippet: %s\n%s", fn, content)
	}
}

func TestProxyAuthModeEnforcement(t *testing.T) {
	srv := newInternalTestServer(t)
	h := srv.Handler()

	// Create owner and a regular member
	owner, err := srv.auth.CreateOwner(context.Background(), "admin", "SuperSecret123!")
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	if _, err := srv.auth.CreateHouseholdUser(context.Background(), auth.CreateUserInput{
		Username:    "alice",
		Password:    "MemberPass123!",
		Role:        "member",
		WeeklyQuota: 5,
	}); err != nil {
		t.Fatalf("create member: %v", err)
	}
	ownerTok, err := srv.auth.CreateSession(context.Background(), owner.ID)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	ownerCookie := &http.Cookie{Name: "vibarr_session", Value: ownerTok}

	// Reject unknown auth_mode value
	req := httptest.NewRequest("PATCH", "/api/v1/settings", bytes.NewBufferString(`{"auth_mode":"bogus"}`))
	req.AddCookie(ownerCookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid auth_mode, got %d: %s", rec.Code, rec.Body.String())
	}

	// Reject proxy_auth when trusted_proxies is empty
	cfgEmpty := DefaultHostingConfig()
	cfgEmpty.TrustedProxies = []string{}
	_ = srv.hosting.apply(cfgEmpty)
	req = httptest.NewRequest("PATCH", "/api/v1/settings", bytes.NewBufferString(`{"auth_mode":"proxy_auth"}`))
	req.AddCookie(ownerCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when enabling proxy_auth with empty trusted_proxies, got %d", rec.Code)
	}

	// Restore narrow loopback trusted proxy and enable proxy_auth
	_ = srv.hosting.apply(DefaultHostingConfig())
	req = httptest.NewRequest("PATCH", "/api/v1/settings", bytes.NewBufferString(`{"auth_mode":"proxy_auth"}`))
	req.AddCookie(ownerCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 enabling proxy_auth, got %d: %s", rec.Code, rec.Body.String())
	}

	// Refuse clearing trusted_proxies while proxy_auth is active
	req = httptest.NewRequest("PATCH", "/api/v1/system/hosting", bytes.NewBufferString(`{"trusted_proxies":[],"cookie_secure_mode":"auto","proxy_auth_header":"Remote-User"}`))
	req.AddCookie(ownerCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 clearing trusted_proxies while proxy_auth active, got %d", rec.Code)
	}

	// 1. Untrusted public peer spoofing Remote-User -> 401
	req = httptest.NewRequest("GET", "/api/v1/auth/me", nil)
	req.RemoteAddr = "198.51.100.77:50000"
	req.Header.Set("Remote-User", "admin")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("untrusted peer spoofing Remote-User must get 401, got %d", rec.Code)
	}

	// 2. Trusted peer with unknown username -> 401 (never auto-creates)
	req = httptest.NewRequest("GET", "/api/v1/auth/me", nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("Remote-User", "ghost")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown Remote-User must get 401, got %d", rec.Code)
	}

	// 3. Trusted peer with duplicate Remote-User headers -> 401
	req = httptest.NewRequest("GET", "/api/v1/auth/me", nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Add("Remote-User", "alice")
	req.Header.Add("Remote-User", "admin")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("duplicate Remote-User headers must get 401, got %d", rec.Code)
	}

	// 4. Trusted peer with valid owner header and allowed Host -> 200 with auth_method=proxy
	req = httptest.NewRequest("GET", "http://vibarr.local/api/v1/auth/me", nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("Remote-User", "admin")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid proxy auth failed: %d %s", rec.Code, rec.Body.String())
	}
	var me map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &me)
	if me["username"] != "admin" || me["auth_method"] != "proxy" {
		t.Fatalf("unexpected proxy auth user: %v", me)
	}

	// 4b. Trusted loopback peer with untrusted DNS-rebinding Host -> 401
	req = httptest.NewRequest("GET", "http://rebind.evil.test:9705/api/v1/auth/me", nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("Remote-User", "admin")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("loopback proxy_auth with rebound Host must get 401, got %d", rec.Code)
	}

	// 5. Member via proxy_auth cannot hit owner-only route (403)
	req = httptest.NewRequest("GET", "http://vibarr.local/api/v1/users", nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("Remote-User", "alice")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("member proxy_auth must get 403 on owner route, got %d", rec.Code)
	}

	// 6. Emergency env override VIBARR_DISABLE_PROXY_AUTH=1 disables header auth
	t.Setenv("VIBARR_DISABLE_PROXY_AUTH", "1")
	req = httptest.NewRequest("GET", "http://vibarr.local/api/v1/auth/me", nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("Remote-User", "admin")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("VIBARR_DISABLE_PROXY_AUTH=1 must reject proxy header, got %d", rec.Code)
	}
}

func TestLocalBypassModeEnforcement(t *testing.T) {
	srv := newInternalTestServer(t)
	h := srv.Handler()

	owner, err := srv.auth.CreateOwner(context.Background(), "admin", "SuperSecret123!")
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	ownerTok, err := srv.auth.CreateSession(context.Background(), owner.ID)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	ownerCookie := &http.Cookie{Name: "vibarr_session", Value: ownerTok}

	// Enabling local_bypass without exact uppercase UNDERSTAND confirmation must be rejected (400)
	req := httptest.NewRequest("PATCH", "/api/v1/settings", bytes.NewBufferString(`{"auth_mode":"local_bypass"}`))
	req.AddCookie(ownerCookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without UNDERSTAND confirmation, got %d %s", rec.Code, rec.Body.String())
	}

	// Enable local_bypass via real owner session with exact UNDERSTAND confirmation
	req = httptest.NewRequest("PATCH", "/api/v1/settings", bytes.NewBufferString(`{"auth_mode":"local_bypass","auth_mode_confirm":"UNDERSTAND"}`))
	req.AddCookie(ownerCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("enabling local_bypass failed: %d %s", rec.Code, rec.Body.String())
	}

	// 1. Direct private LAN peer with NO forwarding headers resolves to the Owner account
	req = httptest.NewRequest("GET", "http://192.168.1.10:9705/api/v1/auth/me", nil)
	req.RemoteAddr = "192.168.1.42:54321"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected direct LAN local_bypass 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var me map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &me)
	if me["auth_method"] != "local_bypass" || me["role"] != "owner" {
		t.Fatalf("local_bypass must resolve to owner account: %v", me)
	}

	// 2. Local bypass Owner can access owner routes on direct LAN (200)
	req = httptest.NewRequest("GET", "http://192.168.1.10:9705/api/v1/users", nil)
	req.RemoteAddr = "192.168.1.42:54321"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("local_bypass owner must get 200 on owner route, got %d", rec.Code)
	}

	// 3. 2FA setup still requires interactive session password/reauth (403)
	req = httptest.NewRequest("POST", "http://192.168.1.10:9705/api/v1/auth/2fa/setup", nil)
	req.RemoteAddr = "192.168.1.42:54321"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("local_bypass must still get 403 on 2FA setup, got %d", rec.Code)
	}

	// 4. Loopback peer WITH X-Forwarded-For (e.g. cloudflared / local nginx) MUST be rejected (401)!
	for _, hdr := range []struct{ k, v string }{
		{"X-Forwarded-For", "203.0.113.9"},
		{"X-Forwarded-For", "garbage-not-an-ip"},
		{"CF-Connecting-IP", "203.0.113.9"},
		{"X-Real-IP", "198.51.100.5"},
	} {
		req = httptest.NewRequest("GET", "/api/v1/auth/me", nil)
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set(hdr.k, hdr.v)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("proxied loopback (%s=%s) must NOT get local_bypass, got %d", hdr.k, hdr.v, rec.Code)
		}
	}

	// 5. Public IP peer gets 401
	req = httptest.NewRequest("GET", "/api/v1/auth/me", nil)
	req.RemoteAddr = "203.0.113.9:54321"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("public IP must get 401 under local_bypass, got %d", rec.Code)
	}
}

func TestLoginRateLimiter(t *testing.T) {
	srv := newInternalTestServer(t)
	h := srv.Handler()
	if _, err := srv.auth.CreateOwner(context.Background(), "admin", "SuperSecret123!"); err != nil {
		t.Fatalf("create owner: %v", err)
	}

	// 10 bad attempts from 198.51.100.10 -> 11th must return 429 with Retry-After
	for i := 0; i < ipMaxFailures; i++ {
		req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewBufferString(`{"username":"admin","password":"wrong"}`))
		req.RemoteAddr = "198.51.100.10:40000"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i+1, rec.Code)
		}
	}
	req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewBufferString(`{"username":"admin","password":"SuperSecret123!"}`))
	req.RemoteAddr = "198.51.100.10:40000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 with Retry-After after %d failures, got %d (Retry-After=%q)", ipMaxFailures, rec.Code, rec.Header().Get("Retry-After"))
	}

	// A different IP can still log in cleanly and resets the username bucket
	req2 := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewBufferString(`{"username":"admin","password":"SuperSecret123!"}`))
	req2.RemoteAddr = "198.51.100.11:40000"
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("different IP valid login should succeed, got %d: %s", rec2.Code, rec2.Body.String())
	}
}

func TestBypassAndAPIKeyPrivilegeEscalationBlocked(t *testing.T) {
	srv := newInternalTestServer(t)
	h := srv.Handler()
	owner, err := srv.auth.CreateOwner(context.Background(), "admin", "SuperSecret123!")
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	member, err := srv.auth.CreateHouseholdUser(context.Background(), auth.CreateUserInput{
		Username: "alice",
		Password: "MemberPassword123!",
		Role:     "member",
	})
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	_, rawKey, err := srv.auth.CreateAPIKey(context.Background(), owner.ID, "automation", []string{"admin"})
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}
	ownerTok, err := srv.auth.CreateSession(context.Background(), owner.ID)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	ownerCookie := &http.Cookie{Name: "vibarr_session", Value: ownerTok}

	// Enable local_bypass via real owner session with exact UNDERSTAND confirmation.
	enableReq := httptest.NewRequest("PATCH", "http://127.0.0.1:9705/api/v1/settings", bytes.NewBufferString(`{"auth_mode":"local_bypass","auth_mode_confirm":"UNDERSTAND"}`))
	enableReq.AddCookie(ownerCookie)
	enableRec := httptest.NewRecorder()
	h.ServeHTTP(enableRec, enableReq)
	if enableRec.Code != http.StatusOK {
		t.Fatalf("enable local_bypass: %d %s", enableRec.Code, enableRec.Body.String())
	}

	// 1. local_bypass cannot promote an existing member to owner.
	promoReq := httptest.NewRequest("PATCH", fmt.Sprintf("http://127.0.0.1:9705/api/v1/users/%d", member.ID), bytes.NewBufferString(`{"role":"owner"}`))
	promoReq.RemoteAddr = "192.168.1.50:41000"
	promoRec := httptest.NewRecorder()
	h.ServeHTTP(promoRec, promoReq)
	if promoRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 promoting member to owner via local_bypass, got %d: %s", promoRec.Code, promoRec.Body.String())
	}

	// 2. local_bypass cannot modify trusted_proxies / hosting config.
	hostBypassReq := httptest.NewRequest("PATCH", "http://127.0.0.1:9705/api/v1/system/hosting", bytes.NewBufferString(`{"trusted_proxies":["198.51.100.1/32"]}`))
	hostBypassReq.RemoteAddr = "192.168.1.50:41001"
	hostBypassRec := httptest.NewRecorder()
	h.ServeHTTP(hostBypassRec, hostBypassReq)
	if hostBypassRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 patching hosting via local_bypass, got %d: %s", hostBypassRec.Code, hostBypassRec.Body.String())
	}

	// 3. API key cannot modify trusted_proxies / hosting config or switch auth_mode to proxy_auth.
	hostKeyReq := httptest.NewRequest("PATCH", "http://127.0.0.1:9705/api/v1/system/hosting", bytes.NewBufferString(`{"trusted_proxies":["198.51.100.1/32"]}`))
	hostKeyReq.RemoteAddr = "198.51.100.9:41002"
	hostKeyReq.Header.Set("X-Api-Key", rawKey)
	hostKeyRec := httptest.NewRecorder()
	h.ServeHTTP(hostKeyRec, hostKeyReq)
	if hostKeyRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 patching hosting via API key, got %d: %s", hostKeyRec.Code, hostKeyRec.Body.String())
	}

	proxyModeReq := httptest.NewRequest("PATCH", "http://127.0.0.1:9705/api/v1/settings", bytes.NewBufferString(`{"auth_mode":"proxy_auth"}`))
	proxyModeReq.RemoteAddr = "198.51.100.9:41003"
	proxyModeReq.Header.Set("X-Api-Key", rawKey)
	proxyModeRec := httptest.NewRecorder()
	h.ServeHTTP(proxyModeRec, proxyModeReq)
	if proxyModeRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 switching to proxy_auth via API key, got %d: %s", proxyModeRec.Code, proxyModeRec.Body.String())
	}
}

func TestReloadAfterRestoreResetsWeakenedAuthMode(t *testing.T) {
	srv := newInternalTestServer(t)
	ctx := context.Background()
	if srv.getAuthMode() != "login" {
		t.Fatalf("expected initial login mode, got %q", srv.getAuthMode())
	}

	// 1. Simulated restored DB containing no_auth when server was in login mode -> must reset to login.
	_ = srv.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'auth_mode', '"no_auth"', '2026-01-01T00:00:00Z') ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`)
		return err
	})
	srv.reloadAfterRestore(ctx)
	if got := srv.getAuthMode(); got != "login" {
		t.Fatalf("expected reloadAfterRestore to reset weakened no_auth to login, got %q", got)
	}

	// 2. Simulated restored DB containing proxy_auth with wide 0.0.0.0/0 trusted proxy -> must reset to login.
	_ = srv.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'auth_mode', '"proxy_auth"', '2026-01-01T00:00:00Z') ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('hosting', 'config', '{"trusted_proxies":["0.0.0.0/0"],"proxy_auth_header":"Remote-User"}', '2026-01-01T00:00:00Z') ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`)
		return err
	})
	srv.reloadAfterRestore(ctx)
	if got := srv.getAuthMode(); got != "login" {
		t.Fatalf("expected reloadAfterRestore to reset wide proxy_auth to login, got %q", got)
	}
}

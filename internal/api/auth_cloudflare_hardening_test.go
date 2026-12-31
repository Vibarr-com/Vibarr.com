package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestCloudflareIdentityPatchRequiresPasswordSession(t *testing.T) {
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
	_, apiKey, err := authSvc.CreateAPIKey(ctx, owner.ID, "admin-key", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	sessTok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	payload := `{"team_name":"myteam","audience":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","identity_login":true,"identity_map":[{"email":"owner@example.com","user_id":1}]}`
	nonIdentityPayload := `{"public_host":"vibarr.example.com"}`

	// 1. Admin API key must get 403 for any PATCH /api/v1/system/cloudflare (identity or non-identity).
	for _, body := range []string{payload, nonIdentityPayload} {
		keyReq := httptest.NewRequest(http.MethodPatch, "http://127.0.0.1:9705/api/v1/system/cloudflare", bytes.NewBufferString(body))
		keyReq.Header.Set("Content-Type", "application/json")
		keyReq.Header.Set("X-Api-Key", apiKey)
		keyRec := httptest.NewRecorder()
		h.ServeHTTP(keyRec, keyReq)
		if keyRec.Code != http.StatusForbidden {
			t.Fatalf("PATCH cloudflare (%s) via API key = %d %s, want 403", body, keyRec.Code, keyRec.Body.String())
		}
	}

	// 2. local_bypass on LAN must get 403 for any PATCH /api/v1/system/cloudflare.
	srv.setAuthMode("local_bypass")
	for _, body := range []string{payload, nonIdentityPayload} {
		lanReq := httptest.NewRequest(http.MethodPatch, "http://192.168.1.10:9705/api/v1/system/cloudflare", bytes.NewBufferString(body))
		lanReq.RemoteAddr = "192.168.1.42:54321"
		lanReq.Header.Set("Content-Type", "application/json")
		lanRec := httptest.NewRecorder()
		h.ServeHTTP(lanRec, lanReq)
		if lanRec.Code != http.StatusForbidden {
			t.Fatalf("PATCH cloudflare (%s) via local_bypass = %d %s, want 403", body, lanRec.Code, lanRec.Body.String())
		}
	}

	// 3. Interactive owner password session succeeds (200).
	srv.setAuthMode("login")
	sessReq := httptest.NewRequest(http.MethodPatch, "http://127.0.0.1:9705/api/v1/system/cloudflare", bytes.NewBufferString(payload))
	sessReq.Header.Set("Content-Type", "application/json")
	sessReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: sessTok})
	sessRec := httptest.NewRecorder()
	h.ServeHTTP(sessRec, sessReq)
	if sessRec.Code != http.StatusOK {
		t.Fatalf("PATCH cloudflare identity_login via session = %d %s, want 200", sessRec.Code, sessRec.Body.String())
	}
}

func TestCreateAPIKeyBlocksProxyAuthAndInvalidSettingsDoesNotMutateDeliveryMode(t *testing.T) {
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
	sessTok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Proxy-authenticated owner must NOT create persistent API keys (403).
	srv.setAuthMode("proxy_auth")
	pReq := httptest.NewRequest(http.MethodPost, "http://vibarr.local/api/v1/auth/api-keys", bytes.NewBufferString(`{"name":"proxy-key","scopes":["admin"]}`))
	pReq.RemoteAddr = "127.0.0.1:50000"
	pReq.Header.Set("Content-Type", "application/json")
	pReq.Header.Set("Remote-User", "owner")
	pRec := httptest.NewRecorder()
	h.ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusForbidden {
		t.Fatalf("POST /api/v1/auth/api-keys via proxy_auth = %d %s, want 403", pRec.Code, pRec.Body.String())
	}

	// 2. Invalid PATCH /api/v1/settings must NOT mutate delivery_mode before validation completes.
	srv.setAuthMode("login")
	beforeMode := srv.ondemand.Config(ctx).DeliveryMode
	badReq := httptest.NewRequest(http.MethodPatch, "http://127.0.0.1:9705/api/v1/settings", bytes.NewBufferString(`{"delivery_mode":"download","auth_mode":"bogus"}`))
	badReq.Header.Set("Content-Type", "application/json")
	badReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: sessTok})
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid settings PATCH = %d, want 400", badRec.Code)
	}
	if afterMode := srv.ondemand.Config(ctx).DeliveryMode; afterMode != beforeMode {
		t.Fatalf("failed settings PATCH mutated delivery_mode from %q to %q", beforeMode, afterMode)
	}
}

func TestTwoFARateLimitTrimsLeadingSpaces(t *testing.T) {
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

	if _, err := authSvc.CreateOwner(ctx, "owner", "StrongPass123!"); err != nil {
		t.Fatal(err)
	}

	// Exhaust 2FA failure bucket for "owner" directly.
	for i := 0; i < userMaxFailures; i++ {
		srv.loginRL.RecordUserFailure("2fa:owner")
	}

	// Attempting login with leading spaces before "owner" and a TOTP code MUST hit the same 2FA bucket (429).
	req := httptest.NewRequest(http.MethodPost, "http://192.168.1.10:9705/api/v1/auth/login",
		bytes.NewBufferString(`{"username":"   owner ","password":"StrongPass123!","totp_code":"000000"}`))
	req.RemoteAddr = "192.168.1.50:54321"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("padded username 2FA attempt = %d %s, want 429", rec.Code, rec.Body.String())
	}
}

package api

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestHostingLoadFromDBPreservesValidFieldsOnInvalidRow(t *testing.T) {
	ctx := context.Background()
	s := newInternalTestServer(t)

	raw := `{
		"base_url": "/media",
		"trusted_proxies": ["10.1.2.3/32", "not-a-cidr", "127.0.0.1/32"],
		"trusted_origins": ["https://tv.example.test", "ftp://bad.example.test"],
		"cookie_secure_mode": "future_mode",
		"proxy_auth_header": "X-Future-User",
		"trust_cloudflare": true
	}`
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO settings (namespace, key, value_json, updated_at)
			VALUES (?, ?, ?, '2026-01-01T00:00:00Z')
			ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json
		`, hostingNamespace, hostingKey, raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	hs := newHostingState("", "")
	hs.loadFromDB(ctx, s.db.Main)
	got := hs.getConfig()

	if got.BaseURL != "/media" {
		t.Errorf("base_url = %q, want /media", got.BaseURL)
	}
	if !slices.Equal(got.TrustedProxies, []string{"10.1.2.3/32", "127.0.0.1/32"}) {
		t.Errorf("trusted_proxies = %v, want valid entries preserved", got.TrustedProxies)
	}
	if !slices.Equal(got.TrustedOrigins, []string{"https://tv.example.test"}) {
		t.Errorf("trusted_origins = %v, want valid origin preserved", got.TrustedOrigins)
	}
	if got.CookieSecureMode != "auto" {
		t.Errorf("cookie_secure_mode = %q, want auto", got.CookieSecureMode)
	}
	if got.ProxyAuthHeader != "Remote-User" {
		t.Errorf("proxy_auth_header = %q, want Remote-User", got.ProxyAuthHeader)
	}
	if !got.TrustCloudflare {
		t.Errorf("trust_cloudflare = false, want true")
	}

	// Missing fields in a partial JSON row inherit DefaultHostingConfig values.
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE settings SET value_json = '{"base_url":"/sub"}'
			WHERE namespace = ? AND key = ?
		`, hostingNamespace, hostingKey)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	hs2 := newHostingState("", "")
	hs2.loadFromDB(ctx, s.db.Main)
	got2 := hs2.getConfig()
	if got2.BaseURL != "/sub" || !slices.Equal(got2.TrustedProxies, DefaultHostingConfig().TrustedProxies) {
		t.Fatalf("partial row load = %+v, want base_url=/sub with default trusted_proxies", got2)
	}

	// Incoming HTTP PATCH must still strictly reject invalid fields.
	owner, err := s.auth.CreateOwner(ctx, "owner", "ownerpass123")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := s.auth.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/system/hosting", strings.NewReader(`{"cookie_secure_mode":"future_mode"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:50000"
	req.AddCookie(&http.Cookie{Name: "vibarr_session", Value: tok})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH with invalid cookie_secure_mode returned %d, want 400", rec.Code)
	}
}

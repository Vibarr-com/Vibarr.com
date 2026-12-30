package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A tunnel that ends at Vibarr passes on every header the visitor sent, so a sign-in header that
// arrives with it was not written by a sign-in proxy.
func TestProxyAuthIgnoresHeaderFromDirectCloudflareTunnel(t *testing.T) {
	srv := newInternalTestServer(t)
	if _, err := srv.auth.CreateOwner(context.Background(), "owner", "OwnerPassword123!"); err != nil {
		t.Fatal(err)
	}
	srv.setAuthMode("proxy_auth")
	h := srv.Handler()
	peer := "127.0.0.1:40000"
	get := func(headers map[string]string) int {
		req := httptest.NewRequest(http.MethodGet, "http://localhost:9705/api/v1/users", nil)
		req.RemoteAddr = peer
		req.Header.Set("Remote-User", "owner")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	tunnel := []map[string]string{
		{"CF-Ray": "8a1b2c3d4e5f", "CF-Connecting-IP": "203.0.113.9"},
		{"CF-Connecting-IP": "203.0.113.9"},
		{"CF-Ray": "8a1b2c3d4e5f"},
	}
	for _, setup := range []string{"", cfSetupNone, cfSetupTunnelHost, cfSetupTunnelDocker} {
		srv.cloudflare.mu.Lock()
		srv.cloudflare.cfg.Setup = setup
		srv.cloudflare.mu.Unlock()
		for _, hdr := range tunnel {
			if code := get(hdr); code != http.StatusUnauthorized {
				t.Errorf("setup %q, headers %v = %d, want 401", setup, hdr, code)
			}
		}
		if code := get(nil); code != http.StatusOK {
			t.Errorf("setup %q, sign-in proxy without Cloudflare = %d, want 200", setup, code)
		}
	}
	// The password sign-in stays open through the tunnel, so nobody is locked out.
	login := httptest.NewRequest(http.MethodPost, "http://localhost:9705/api/v1/auth/login", strings.NewReader(`{"username":"owner","password":"OwnerPassword123!"}`))
	login.RemoteAddr = "127.0.0.1:40000"
	login.Header.Set("Content-Type", "application/json")
	login.Header.Set("CF-Ray", "8a1b2c3d4e5f")
	login.Header.Set("CF-Connecting-IP", "203.0.113.9")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, login)
	if rec.Code != http.StatusOK || len(rec.Result().Cookies()) == 0 {
		t.Errorf("password sign-in through the tunnel = %d %s, want 200 and a session", rec.Code, rec.Body.String())
	}
	// The owner said a proxy of their own stands between Cloudflare and Vibarr.
	srv.cloudflare.mu.Lock()
	srv.cloudflare.cfg.Setup = cfSetupProxied
	srv.cloudflare.mu.Unlock()
	if code := get(tunnel[0]); code != http.StatusOK {
		t.Errorf("sign-in proxy behind Cloudflare = %d, want 200", code)
	}
	// With a forwarded port Cloudflare itself connects, even when its ranges are listed as trusted.
	cfg := DefaultHostingConfig()
	cfg.TrustedProxies = append(cfg.TrustedProxies, "104.16.0.0/13")
	if err := srv.hosting.apply(cfg); err != nil {
		t.Fatal(err)
	}
	peer = "104.16.1.1:40000"
	if code := get(tunnel[0]); code != http.StatusUnauthorized {
		t.Errorf("header straight from a Cloudflare address = %d, want 401", code)
	}
}

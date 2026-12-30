package api

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestClientIPHandlesPortSuffixedProxyHeaders(t *testing.T) {
	hs := newHostingState("", "")
	cfg := DefaultHostingConfig()
	cfg.TrustedProxies = []string{"127.0.0.1/32", "172.16.0.0/12"}
	cfg.TrustCloudflare = true
	if err := hs.apply(cfg); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		header string
		value  string
		want   string
	}{
		{"xff_ipv4_port", "X-Forwarded-For", "203.0.113.5:54321, 172.18.0.2:41234", "203.0.113.5"},
		{"xff_ipv6_port", "X-Forwarded-For", "[2001:db8::9]:12345", "2001:db8::9"},
		{"x_real_ip_port", "X-Real-IP", "198.51.100.7:8080", "198.51.100.7"},
		{"cf_connecting_ip_port", "CF-Connecting-IP", "203.0.113.9:443", "203.0.113.9"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
			req.RemoteAddr = "127.0.0.1:9999"
			req.Header.Set(tc.header, tc.value)
			got := hs.clientIP(req).String()
			if got != tc.want {
				t.Fatalf("clientIP(%s=%q) = %q, want %q", tc.header, tc.value, got, tc.want)
			}
		})
	}
}

func TestHostingLoadFromDBPreservesEnvBaseURLFallback(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	// Saved hosting config with blank base_url (e.g. user edited TrustedProxies before setting VIBARR_BASE_URL).
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('hosting', 'config', '{"base_url":"","trusted_proxies":["127.0.0.1/32"],"cookie_secure_mode":"auto","proxy_auth_header":"Remote-User"}', '2026-12-13T00:00:00Z')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	hs := newHostingState("/vibarr", "")
	hs.loadFromDB(ctx, dbm.Main)
	if got := hs.getConfig().BaseURL; got != "/vibarr" {
		t.Fatalf("expected VIBARR_BASE_URL /vibarr preserved when saved base_url is empty, got %q", got)
	}

	// Explicit non-empty saved base_url in DB still wins over env default.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`UPDATE settings SET value_json = '{"base_url":"/media","trusted_proxies":["127.0.0.1/32"],"cookie_secure_mode":"auto","proxy_auth_header":"Remote-User"}' WHERE namespace = 'hosting' AND key = 'config'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	hs2 := newHostingState("/vibarr", "")
	hs2.loadFromDB(ctx, dbm.Main)
	if got := hs2.getConfig().BaseURL; got != "/media" {
		t.Fatalf("expected explicit saved base_url /media to win, got %q", got)
	}
}

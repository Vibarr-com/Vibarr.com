package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func newDevResetServer(t *testing.T) (*api.Server, *auth.Service) {
	t.Helper()
	cfg := &config.Config{Host: "127.0.0.1", Port: 9705, ConfigDir: t.TempDir(), DevReset: true}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	authSvc := auth.NewService(dbm, 168)
	return api.NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm)), authSvc
}

// The --dev-reset endpoint wipes every account, so it must only answer a browser that is talking
// straight to the loopback listener: not a reverse proxy on the same host (which also connects from
// 127.0.0.1) and not a DNS-rebinding page whose Host header is an outside name.
func TestDevResetRefusesProxiedAndRebindingRequests(t *testing.T) {
	srv, authSvc := newDevResetServer(t)
	h := srv.Handler()
	ctx := context.Background()
	if _, err := authSvc.CreateOwner(ctx, "owner", "ownerpass123"); err != nil {
		t.Fatal(err)
	}

	refused := []map[string]string{
		{"X-Forwarded-For": "203.0.113.9"},
		{"CF-Connecting-IP": "203.0.113.9"},
		{"X-Real-IP": "203.0.113.9"},
		{"Forwarded": "for=203.0.113.9;proto=https"},
		{"True-Client-IP": "203.0.113.9"},
		{"X-Forwarded-Host": "vibarr.example.com", "X-Forwarded-Proto": "https"},
		{"Via": "1.1 edge"},
		{"Host": "evil.example.com:9705"},
		{"Host": "192.168.1.20:9705"},
	}
	for _, hdr := range refused {
		rec := doAs(h, http.MethodPost, "/api/v1/auth/dev-reset", "", "127.0.0.1:50000", nil, hdr)
		if rec.Code != http.StatusForbidden {
			t.Errorf("dev-reset with %v = %d, want 403", hdr, rec.Code)
		}
		if has, _ := authSvc.HasAnyUser(ctx); !has {
			t.Fatalf("dev-reset with %v wiped the owner account", hdr)
		}
	}
	if rec := doAs(h, http.MethodPost, "/api/v1/auth/dev-reset", "", "192.168.1.50:50000", nil, map[string]string{"Host": "127.0.0.1:9705"}); rec.Code != http.StatusForbidden {
		t.Fatalf("dev-reset from a LAN peer = %d, want 403", rec.Code)
	}

	for _, host := range []string{"127.0.0.1:9705", "localhost:9705", "[::1]:9705"} {
		if has, _ := authSvc.HasAnyUser(ctx); !has {
			if _, err := authSvc.CreateOwner(ctx, "owner", "ownerpass123"); err != nil {
				t.Fatal(err)
			}
		}
		rec := doAs(h, http.MethodPost, "/api/v1/auth/dev-reset", "", "127.0.0.1:50000", nil, map[string]string{"Host": host})
		if rec.Code != http.StatusOK {
			t.Fatalf("direct loopback dev-reset (Host %s) = %d, want 200: %s", host, rec.Code, rec.Body.String())
		}
		if has, _ := authSvc.HasAnyUser(ctx); has {
			t.Fatalf("direct loopback dev-reset (Host %s) did not reset", host)
		}
	}
}

// Local LAN Bypass must not treat a request as "direct LAN" when any reverse-proxy marker is
// present: a proxy on the same host connects from 127.0.0.1 for every internet visitor.
func TestLocalBypassRefusedBehindAnyProxyMarker(t *testing.T) {
	srv, _, _, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	if rec := doAs(h, http.MethodPatch, "/api/v1/settings", `{"auth_mode":"local_bypass","auth_mode_confirm":"UNDERSTAND"}`, "", ownerC, nil); rec.Code != http.StatusOK {
		t.Fatalf("enable local_bypass: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAs(h, http.MethodGet, "http://192.168.1.10:9705/api/v1/auth/me", "", "192.168.1.50:40000", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("direct LAN request with local_bypass = %d, want 200", rec.Code)
	}
	for _, hdr := range []map[string]string{
		{"X-Forwarded-For": "203.0.113.9"},
		{"X-Real-IP": "203.0.113.9"},
		{"X-Forwarded-Proto": "https"},
		{"X-Forwarded-Host": "vibarr.example.com"},
		{"X-Forwarded-Port": "443"},
		{"X-Forwarded-Server": "edge"},
		{"X-Forwarded-Ssl": "on"},
		{"Via": "1.1 edge"},
		{"X-Original-Forwarded-For": "203.0.113.9"},
		{"X-Client-IP": "203.0.113.9"},
		{"X-Cluster-Client-IP": "203.0.113.9"},
		{"Fastly-Client-IP": "203.0.113.9"},
		{"Fly-Client-IP": "203.0.113.9"},
		{"X-Envoy-External-Address": "203.0.113.9"},
		{"X-Azure-ClientIP": "203.0.113.9"},
		{"Tailscale-User-Login": "someone@example.com"},
		{"Cf-Ray": "8a1b2c3d4e5f"},
	} {
		for _, peer := range []string{"127.0.0.1:40000", "172.17.0.1:40000"} {
			if rec := doAs(h, http.MethodGet, "http://127.0.0.1:9705/api/v1/auth/me", "", peer, nil, hdr); rec.Code != http.StatusUnauthorized {
				t.Errorf("local_bypass from %s with proxy marker %v = %d, want 401", peer, hdr, rec.Code)
			}
		}
	}
}

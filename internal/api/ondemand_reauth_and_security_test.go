package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestProxyClientIPStopsAtMalformedXFF(t *testing.T) {
	f := newCloudflareFixture(t)
	if err := f.s.hosting.apply(HostingConfig{TrustedProxies: []string{"127.0.0.1"}}); err != nil {
		t.Fatalf("apply hosting: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	req.Header.Set("X-Forwarded-For", "198.51.100.77, unknown")

	got := f.s.hosting.clientIP(req)
	if got != netip.MustParseAddr("127.0.0.1") {
		t.Fatalf("clientIP with malformed rightmost XFF = %s, want peer 127.0.0.1", got)
	}
}

func TestCloudflareTrustSuggestionRejectsLocalGateway(t *testing.T) {
	f := newCloudflareFixture(t)
	f.s.cloudflare.ifaceAddrs = func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("172.18.0.2"), Mask: net.CIDRMask(16, 32)},
		}, nil
	}
	cfg := CloudflareConfig{Setup: cfSetupTunnelDocker, PublicHost: "watch.example.com"}
	_, _, ranges := f.s.cloudflare.snapshot()

	gwReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/cloudflare/check", nil)
	gwReq.RemoteAddr = "172.18.0.1:50000"
	gwReq.Header.Set("CF-Ray", "8f1c2d3e4f5a6b7c-ATL")
	gwReq.Header.Set("CF-Connecting-IP", "203.0.113.9")
	gwView := f.s.cloudflare.view(gwReq, ranges)
	if sug := f.s.cloudflare.trustSuggestion(gwReq, cfg, gwView, ranges); sug != nil {
		t.Fatalf("expected nil trustSuggestion for bridge gateway 172.18.0.1, got %+v", sug)
	}

	tunReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/cloudflare/check", nil)
	tunReq.RemoteAddr = "172.18.0.5:50000"
	tunReq.Header.Set("CF-Ray", "8f1c2d3e4f5a6b7c-ATL")
	tunReq.Header.Set("CF-Connecting-IP", "203.0.113.9")
	tunView := f.s.cloudflare.view(tunReq, ranges)
	sug := f.s.cloudflare.trustSuggestion(tunReq, cfg, tunView, ranges)
	if sug == nil || sug.Address != "172.18.0.5/32" {
		t.Fatalf("expected trustSuggestion 172.18.0.5/32 for tunnel peer, got %+v", sug)
	}
}

func TestCloudflareApplyAndUndoRequireInteractiveSession(t *testing.T) {
	f := newCloudflareFixture(t)
	ctx := context.Background()
	_, apiKey, err := f.s.auth.CreateAPIKey(ctx, f.ids["owner"], "admin-automation", []string{auth.ScopeAdmin})
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}

	// Dry-run preview works with an owner API key, but live apply and undo require an interactive session.
	dryReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/cloudflare/apply",
		strings.NewReader(`{"setup":"tunnel_docker","public_host":"watch.example.com","dry_run":true}`))
	dryReq.RemoteAddr = cfLANClient
	dryReq.Header.Set("Content-Type", "application/json")
	dryReq.Header.Set("X-Api-Key", apiKey)
	dryRec := httptest.NewRecorder()
	f.h.ServeHTTP(dryRec, dryReq)
	if dryRec.Code != http.StatusOK {
		t.Fatalf("dry-run apply with API key = %d, want 200: %s", dryRec.Code, dryRec.Body.String())
	}

	applyReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/cloudflare/apply",
		strings.NewReader(`{"setup":"tunnel_docker","public_host":"watch.example.com","dry_run":false}`))
	applyReq.RemoteAddr = cfLANClient
	applyReq.Header.Set("Content-Type", "application/json")
	applyReq.Header.Set("X-Api-Key", apiKey)
	applyRec := httptest.NewRecorder()
	f.h.ServeHTTP(applyRec, applyReq)
	if applyRec.Code != http.StatusForbidden {
		t.Fatalf("live apply with API key = %d, want 403: %s", applyRec.Code, applyRec.Body.String())
	}

	undoReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/cloudflare/undo", nil)
	undoReq.RemoteAddr = cfLANClient
	undoReq.Header.Set("X-Api-Key", apiKey)
	undoRec := httptest.NewRecorder()
	f.h.ServeHTTP(undoRec, undoReq)
	if undoRec.Code != http.StatusForbidden {
		t.Fatalf("undo with API key = %d, want 403: %s", undoRec.Code, undoRec.Body.String())
	}
}

func TestOnDemandStreamStillAllowedChecksRoleAndPermission(t *testing.T) {
	f := newCloudflareFixture(t)
	ctx := context.Background()

	allow := true
	if err := f.s.auth.UpdateHouseholdUser(ctx, f.ids["member"], auth.UpdateUserInput{CanStreamOnDemand: &allow}); err != nil {
		t.Fatalf("enable ondemand for member: %v", err)
	}

	ownerReq := httptest.NewRequest(http.MethodGet, "/api/v1/ondemand/sessions/s1/stream", nil)
	ownerReq.AddCookie(f.owner)
	if !f.s.ondemandUserStillAuthorized(ownerReq, "owner") {
		t.Fatal("owner on-demand stream must remain allowed when role matches")
	}
	if f.s.ondemandUserStillAuthorized(ownerReq, "") {
		t.Fatal("empty role must fail closed")
	}

	memberReq := httptest.NewRequest(http.MethodGet, "/api/v1/ondemand/sessions/s1/stream", nil)
	memberReq.AddCookie(f.member)
	if !f.s.ondemandUserStillAuthorized(memberReq, "member") {
		t.Fatal("member with can_stream_ondemand=true must remain allowed")
	}

	// Revoking can_stream_ondemand must immediately fail re-authorization on active streams.
	deny := false
	if err := f.s.auth.UpdateHouseholdUser(ctx, f.ids["member"], auth.UpdateUserInput{CanStreamOnDemand: &deny}); err != nil {
		t.Fatalf("disable ondemand for member: %v", err)
	}
	if f.s.ondemandUserStillAuthorized(memberReq, "member") {
		t.Fatal("member with revoked can_stream_ondemand must be denied on re-check")
	}

	// Revoking owner's session must immediately fail re-authorization.
	if err := f.s.auth.RevokeSession(ctx, f.owner.Value); err != nil {
		t.Fatalf("RevokeSession: %v", err)
	}
	if f.s.ondemandUserStillAuthorized(ownerReq, "owner") {
		t.Fatal("revoked owner session must fail re-check")
	}
}

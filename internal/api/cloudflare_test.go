package api

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

const (
	cfTunnelPeer   = "172.18.0.5:40000"
	cfLANClient    = "192.168.1.50:51000"
	cfLoopback     = "127.0.0.1:52000"
	cfPublicClient = "203.0.113.9:53000"
	cfEdgePeer     = "104.16.0.10:44000"
	cfVisitorIP    = "198.51.100.77"
	cfPublicHost   = "vibarr.example.com"
)

type cfFixture struct {
	t      *testing.T
	s      *Server
	h      http.Handler
	certs  *fakeAccessCerts
	clock  *testClock
	owner  *http.Cookie
	member *http.Cookie
	kid    *http.Cookie
	ids    map[string]int64
}

func newCloudflareFixture(t *testing.T) *cfFixture {
	t.Helper()
	keyA, _, _ := accessTestKeys(t)
	s := newInternalTestServer(t)
	f := &cfFixture{t: t, s: s, certs: newFakeAccessCerts(t), ids: map[string]int64{}}
	f.certs.setKey("kid-a", &keyA.PublicKey)
	f.clock = &testClock{t: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)}
	s.cloudflare.client = f.certs.srv.Client()
	s.cloudflare.certsBase = f.certs.srv.URL
	s.cloudflare.now = f.clock.now

	ctx := context.Background()
	owner, err := s.auth.CreateOwner(ctx, "owner", "ownerpass123")
	if err != nil {
		t.Fatal(err)
	}
	f.ids["owner"] = owner.ID
	f.owner = f.session(owner.ID)
	for _, role := range []string{"member", "kid"} {
		u, err := s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: role + "one", Password: "householdpass1", Role: role})
		if err != nil {
			t.Fatal(err)
		}
		f.ids[role] = u.ID
	}
	f.member = f.session(f.ids["member"])
	f.kid = f.session(f.ids["kid"])
	f.h = s.Handler()
	return f
}

func (f *cfFixture) session(userID int64) *http.Cookie {
	f.t.Helper()
	tok, err := f.s.auth.CreateSession(context.Background(), userID)
	if err != nil {
		f.t.Fatal(err)
	}
	return &http.Cookie{Name: auth.SessionCookieName, Value: tok}
}

func (f *cfFixture) token(email string) string {
	keyA, _, _ := accessTestKeys(f.t)
	return signAccessToken(f.t, keyA, "kid-a", accessClaimsAt(f.clock.now(), email))
}

// do sends one request straight into the handler chain as if it arrived from remoteAddr.
func (f *cfFixture) do(method, path, body, remoteAddr string, cookie *http.Cookie, hdr map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Host = "127.0.0.1:9705"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.RemoteAddr = remoteAddr
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range hdr {
		if strings.EqualFold(k, "Host") {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

// tunnelHeaders are the headers a Cloudflare tunnel adds for a visitor; token "" leaves the sign-in token out.
func tunnelHeaders(token string) map[string]string {
	h := map[string]string{
		"Host":              cfPublicHost,
		"CF-Connecting-IP":  cfVisitorIP,
		"CF-Ray":            "8f1c2d3e4f5a6b7c-ATL",
		"CF-Visitor":        `{"scheme":"https"}`,
		"X-Forwarded-For":   cfVisitorIP,
		"X-Forwarded-Proto": "https",
		"Cdn-Loop":          "cloudflare",
	}
	if token != "" {
		h[accessTokenHeader] = token
	}
	return h
}

func (f *cfFixture) trustTunnelPeer() {
	f.t.Helper()
	cfg := f.s.hosting.getConfig()
	cfg.TrustedProxies = append(cfg.TrustedProxies, "172.18.0.5/32")
	cfg.TrustCloudflare = true
	if err := f.s.hosting.apply(cfg); err != nil {
		f.t.Fatal(err)
	}
}

func (f *cfFixture) patch(body, remoteAddr string, hdr map[string]string) *httptest.ResponseRecorder {
	return f.do(http.MethodPatch, "/api/v1/system/cloudflare", body, remoteAddr, f.owner, hdr)
}

// requireToken turns the sign-in requirement on from the machine Vibarr runs on.
func (f *cfFixture) requireToken(extra string) {
	f.t.Helper()
	body := `{"team_name":"` + testAccessTeam + `","audience":"` + testAccessAudience + `","require_access_token":true` + extra + `}`
	if rec := f.patch(body, cfLoopback, nil); rec.Code != http.StatusOK {
		f.t.Fatalf("turn on require token: %d %s", rec.Code, rec.Body.String())
	}
}

func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("response is not JSON: %v: %s", err, rec.Body.String())
	}
	return out
}

func TestCloudflareIsInactiveUntilTheOwnerTurnsItOn(t *testing.T) {
	f := newCloudflareFixture(t)
	cfg := f.s.cloudflare.config()
	if cfg.RequireAccessToken || cfg.OnlyViaCloudflare || cfg.IdentityLogin || cfg.AllowAPIKeys || cfg.Setup != "" {
		t.Fatalf("fresh install has Cloudflare options on: %+v", cfg)
	}
	hosting := f.s.hosting.getConfig()
	if hosting.TrustCloudflare || !slices.Equal(hosting.TrustedProxies, []string{"127.0.0.1/32", "::1/128"}) || len(hosting.TrustedOrigins) != 0 {
		t.Fatalf("fresh install hosting defaults changed: %+v", hosting)
	}
	for _, remote := range []string{cfPublicClient, cfTunnelPeer, cfLANClient} {
		if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", remote, f.owner, tunnelHeaders("")); rec.Code != http.StatusOK {
			t.Fatalf("with nothing turned on, a signed-in request from %s = %d, want 200", remote, rec.Code)
		}
	}
	// A valid Cloudflare token must not sign anybody in unless identity sign-in was turned on.
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", "127.0.0.1:1", nil, tunnelHeaders(f.token("owner@example.com"))); rec.Code != http.StatusUnauthorized {
		t.Fatalf("token alone on a default install = %d, want 401", rec.Code)
	}
}

func TestCloudflareRoutesAreOwnerOnly(t *testing.T) {
	f := newCloudflareFixture(t)
	routes := []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/system/cloudflare", ""},
		{http.MethodPatch, "/api/v1/system/cloudflare", `{"public_host":"vibarr.example.com"}`},
		{http.MethodPost, "/api/v1/system/cloudflare/check", `{}`},
		{http.MethodPost, "/api/v1/system/cloudflare/probe", `{"public_host":"vibarr.example.com"}`},
		{http.MethodPost, "/api/v1/system/cloudflare/apply", `{"setup":"tunnel_docker","public_host":"vibarr.example.com","dry_run":true}`},
		{http.MethodPost, "/api/v1/system/cloudflare/undo", `{}`},
		{http.MethodPost, "/api/v1/system/cloudflare/ranges/refresh", `{}`},
	}
	registered := 0
	for _, spec := range f.s.Routes() {
		if strings.Contains(spec.Pattern, "/system/cloudflare") {
			registered++
			if spec.Public {
				t.Errorf("%s is registered as public", spec.Pattern)
			}
		}
	}
	if registered != len(routes) {
		t.Fatalf("%d cloudflare routes registered, this test covers %d", registered, len(routes))
	}
	for _, rt := range routes {
		if rec := f.do(rt.method, rt.path, rt.body, cfLANClient, nil, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s = %d, want 401", rt.method, rt.path, rec.Code)
		}
		if rec := f.do(rt.method, rt.path, rt.body, cfLANClient, f.member, nil); rec.Code != http.StatusForbidden {
			t.Errorf("member %s %s = %d, want 403", rt.method, rt.path, rec.Code)
		}
		if rec := f.do(rt.method, rt.path, rt.body, cfLANClient, f.kid, nil); rec.Code != http.StatusForbidden {
			t.Errorf("kid %s %s = %d, want 403", rt.method, rt.path, rec.Code)
		}
	}
	if cfg := f.s.cloudflare.config(); cfg.PublicHost != "" || cfg.Setup != "" {
		t.Fatalf("a refused request changed the configuration: %+v", cfg)
	}
	if rec := f.do(http.MethodGet, "/api/v1/system/cloudflare", "", cfLANClient, f.owner, nil); rec.Code != http.StatusOK {
		t.Fatalf("owner GET = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCloudflareSettingsChangesArePartial(t *testing.T) {
	f := newCloudflareFixture(t)
	first := `{"setup":"tunnel_docker","public_host":"https://Vibarr.Example.com/some/page","team_name":"https://HomeTeam.cloudflareaccess.com","audience":" ` +
		strings.ToUpper(testAccessAudience) + ` ","allow_api_keys":true,"identity_map":[{"email":"Mum@Example.com","user_id":` + jsonInt(f.ids["member"]) + `}]}`
	if rec := f.patch(first, cfLANClient, nil); rec.Code != http.StatusOK {
		t.Fatalf("first patch: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.patch(`{"identity_login":true}`, cfLANClient, nil); rec.Code != http.StatusOK {
		t.Fatalf("single-field patch: %d %s", rec.Code, rec.Body.String())
	}
	cfg := f.s.cloudflare.config()
	want := CloudflareConfig{
		Setup: "tunnel_docker", PublicHost: cfPublicHost, TeamName: testAccessTeam, Audience: testAccessAudience,
		AllowAPIKeys: true, IdentityLogin: true,
		IdentityMap: []CloudflareIdentity{{Email: "mum@example.com", UserID: f.ids["member"], Username: "memberone"}},
	}
	if cfg.Setup != want.Setup || cfg.PublicHost != want.PublicHost || cfg.TeamName != want.TeamName || cfg.Audience != want.Audience ||
		cfg.AllowAPIKeys != want.AllowAPIKeys || cfg.IdentityLogin != want.IdentityLogin || !slices.Equal(cfg.IdentityMap, want.IdentityMap) {
		t.Fatalf("after a one-field patch the configuration is %+v, want %+v", cfg, want)
	}

	// The saved state survives a restart.
	reloaded := newCloudflareState(newHostingState("", ""))
	reloaded.loadFromDB(context.Background(), f.s.db.Main)
	if got := reloaded.config(); got.TeamName != testAccessTeam || !got.IdentityLogin || len(got.IdentityMap) != 1 {
		t.Fatalf("reloaded configuration = %+v", got)
	}

	for name, body := range map[string]string{
		"unknown field":         `{"tunnel_token":"abc"}`,
		"bad setup":             `{"setup":"everything"}`,
		"bad host":              `{"public_host":"not a host"}`,
		"number address":        `{"public_host":"203.0.113.9"}`,
		"bad team":              `{"team_name":"evil.example.com"}`,
		"bad audience":          `{"audience":"zz"}`,
		"unknown account":       `{"identity_map":[{"email":"a@example.com","user_id":99999}]}`,
		"duplicate address":     `{"identity_map":[{"email":"a@example.com","user_id":` + jsonInt(f.ids["member"]) + `},{"email":"A@example.com","user_id":` + jsonInt(f.ids["kid"]) + `}]}`,
		"unicode address":       `{"identity_map":[{"email":"ówner@example.com","user_id":` + jsonInt(f.ids["member"]) + `}]}`,
		"only-through, tunnel":  `{"only_via_cloudflare":true}`,
		"clear team while used": `{"team_name":"","audience":""}`,
	} {
		before := f.s.cloudflare.config()
		if rec := f.patch(body, cfLoopback, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400 (%s)", name, rec.Code, rec.Body.String())
		}
		if after := f.s.cloudflare.config(); !slices.Equal(after.IdentityMap, before.IdentityMap) || after.TeamName != before.TeamName || after.Setup != before.Setup {
			t.Errorf("%s: a refused patch changed the configuration", name)
		}
	}
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestRequireSignInTokenGatesEverythingThatIsNotStraightFromTheLocalNetwork(t *testing.T) {
	f := newCloudflareFixture(t)
	f.trustTunnelPeer()
	f.requireToken("")
	good := f.token("visitor@example.com")

	// Through the tunnel without a token: refused before any Vibarr route, public ones included.
	for _, path := range []string{"/", "/ping", "/api/v1/health", "/api/v1/auth/status", "/api/v1/auth/me", "/assets/app.js"} {
		rec := f.do(http.MethodGet, path, "", cfTunnelPeer, f.owner, tunnelHeaders(""))
		if rec.Code != http.StatusForbidden {
			t.Errorf("tokenless tunnel request for %s = %d, want 403", path, rec.Code)
		}
	}
	rec := f.do(http.MethodPost, "/api/v1/auth/login", `{"username":"owner","password":"ownerpass123"}`, cfTunnelPeer, nil, tunnelHeaders(""))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "cloudflare_required") {
		t.Fatalf("tokenless login through the tunnel = %d %s, want 403 cloudflare_required", rec.Code, rec.Body.String())
	}

	// With a valid token the request reaches Vibarr, whose own checks still decide.
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfTunnelPeer, f.owner, tunnelHeaders(good)); rec.Code != http.StatusOK {
		t.Fatalf("valid token + session = %d, want 200", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfTunnelPeer, nil, tunnelHeaders(good)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("valid token without a Vibarr session = %d, want 401 (the token must not sign anyone in)", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/api/v1/system/cloudflare", "", cfTunnelPeer, f.member, tunnelHeaders(good)); rec.Code != http.StatusForbidden {
		t.Fatalf("valid token + member session on an owner route = %d, want 403", rec.Code)
	}
	bad := tunnelHeaders(good)
	bad["X-Api-Key"] = "vbr_not-a-real-key"
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfTunnelPeer, nil, bad); rec.Code != http.StatusUnauthorized {
		t.Fatalf("valid token + invalid API key = %d, want 401", rec.Code)
	}

	// Tokens that do not verify are refused exactly like a missing one.
	keyA, keyB, _ := accessTestKeys(t)
	expired := accessClaimsAt(f.clock.now(), "visitor@example.com")
	expired["exp"] = f.clock.now().Add(-time.Hour).Unix()
	otherApp := accessClaimsAt(f.clock.now(), "visitor@example.com")
	otherApp["aud"] = []string{strings.Repeat("ab", 32)}
	for name, tok := range map[string]string{
		"expired":           signAccessToken(t, keyA, "kid-a", expired),
		"other application": signAccessToken(t, keyA, "kid-a", otherApp),
		"other team's key":  signAccessToken(t, keyB, "kid-a", accessClaimsAt(f.clock.now(), "visitor@example.com")),
		"garbage":           "abc.def.ghi",
	} {
		if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfTunnelPeer, f.owner, tunnelHeaders(tok)); rec.Code != http.StatusForbidden {
			t.Errorf("%s token = %d, want 403", name, rec.Code)
		}
	}

	// Straight from the local network (no proxy headers): the existing rules apply, no token needed.
	for _, remote := range []string{cfLANClient, cfLoopback} {
		if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", remote, f.owner, nil); rec.Code != http.StatusOK {
			t.Errorf("direct local request from %s = %d, want 200", remote, rec.Code)
		}
		if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", remote, nil, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("direct local request without a session from %s = %d, want 401", remote, rec.Code)
		}
	}

	// From the internet without Cloudflare (an open port): refused without a token.
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfPublicClient, f.owner, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("direct public request = %d, want 403", rec.Code)
	}
	// A local peer that carries proxy headers is not "straight from the local network".
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfLANClient, f.owner, map[string]string{"X-Forwarded-For": "203.0.113.9"}); rec.Code != http.StatusForbidden {
		t.Fatalf("proxied local peer without a token = %d, want 403", rec.Code)
	}
	// A repeated token header is ambiguous and refused.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	req.RemoteAddr = cfTunnelPeer
	for k, v := range tunnelHeaders("") {
		req.Header.Set(k, v)
	}
	req.Header.Add(accessTokenHeader, "abc.def.ghi")
	req.Header.Add(accessTokenHeader, good)
	req.AddCookie(f.owner)
	dup := httptest.NewRecorder()
	f.h.ServeHTTP(dup, req)
	if dup.Code != http.StatusForbidden {
		t.Fatalf("two token headers = %d, want 403", dup.Code)
	}
}

// A valid signed token is accepted by the gate from any peer, because the signature and the
// audience are the proof of sign-in. It grants nothing beyond passing the gate: no session, and
// (see the identity tests) no sign-in by identity away from the Cloudflare path.
func TestValidTokenFromUntrustedPeerPassesTheGateButGrantsNothingElse(t *testing.T) {
	f := newCloudflareFixture(t)
	f.trustTunnelPeer()
	f.requireToken("")
	hdr := map[string]string{accessTokenHeader: f.token("owner@example.com")}
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfPublicClient, nil, hdr); rec.Code != http.StatusUnauthorized {
		t.Fatalf("valid token from an untrusted peer without a session = %d, want 401", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfPublicClient, f.owner, hdr); rec.Code != http.StatusOK {
		t.Fatalf("valid token from an untrusted peer with a session = %d, want 200", rec.Code)
	}
}

func TestAPIKeysPassWithoutATokenOnlyWhenTheOwnerAllowsIt(t *testing.T) {
	f := newCloudflareFixture(t)
	f.trustTunnelPeer()
	f.requireToken("")
	_, key, err := f.s.auth.CreateAPIKey(context.Background(), f.ids["owner"], "script", []string{auth.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	withKey := func(k string) map[string]string {
		h := tunnelHeaders("")
		h["X-Api-Key"] = k
		return h
	}
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfTunnelPeer, nil, withKey(key)); rec.Code != http.StatusForbidden {
		t.Fatalf("API key without a token while the option is off = %d, want 403", rec.Code)
	}
	if rec := f.patch(`{"allow_api_keys":true}`, cfLoopback, nil); rec.Code != http.StatusOK {
		t.Fatalf("allow api keys: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfTunnelPeer, nil, withKey(key)); rec.Code != http.StatusOK {
		t.Fatalf("valid API key through a path with no sign-in = %d, want 200", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfTunnelPeer, nil, withKey("vbr_wrong")); rec.Code != http.StatusForbidden {
		t.Fatalf("invalid API key = %d, want 403", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/", "", cfTunnelPeer, nil, withKey(key)); rec.Code != http.StatusForbidden {
		t.Fatalf("API key on a non-API page = %d, want 403", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfTunnelPeer, f.owner, tunnelHeaders("")); rec.Code != http.StatusForbidden {
		t.Fatalf("session cookie without a token must still be refused = %d", rec.Code)
	}
	// With a valid token an invalid key is still refused by Vibarr itself.
	both := withKey("vbr_wrong")
	both[accessTokenHeader] = f.token("visitor@example.com")
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfTunnelPeer, nil, both); rec.Code != http.StatusUnauthorized {
		t.Fatalf("valid token + invalid API key = %d, want 401", rec.Code)
	}
}

func TestSpoofedCloudflareHeadersFromUntrustedPeersHaveNoEffect(t *testing.T) {
	f := newCloudflareFixture(t)
	f.trustTunnelPeer()

	spoof := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	spoof.RemoteAddr = cfPublicClient
	for k, v := range tunnelHeaders("") {
		spoof.Header.Set(k, v)
	}
	if got := f.s.hosting.clientIP(spoof).String(); got != "203.0.113.9" {
		t.Fatalf("visitor address for a spoofing public peer = %s, want its own address", got)
	}
	if f.s.hosting.shouldUseSecureCookie(spoof, false) {
		t.Fatal("spoofed X-Forwarded-Proto from an untrusted peer switched on Secure cookies")
	}
	_, _, ranges := f.s.cloudflare.snapshot()
	if arrivedThroughCloudflare(f.s.cloudflare.config(), f.s.cloudflare.view(spoof, ranges)) {
		t.Fatal("a public peer with copied headers was treated as arriving through the tunnel")
	}

	real := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	real.RemoteAddr = cfTunnelPeer
	for k, v := range tunnelHeaders("") {
		real.Header.Set(k, v)
	}
	if got := f.s.hosting.clientIP(real).String(); got != cfVisitorIP {
		t.Fatalf("visitor address through the trusted tunnel = %s, want %s", got, cfVisitorIP)
	}

	// Identity sign-in ignores a perfectly valid token when the request is not on the Cloudflare path.
	body := `{"team_name":"` + testAccessTeam + `","audience":"` + testAccessAudience + `","identity_login":true,"identity_map":[{"email":"owner@example.com","user_id":` + jsonInt(f.ids["owner"]) + `}]}`
	if rec := f.patch(body, cfLoopback, nil); rec.Code != http.StatusOK {
		t.Fatalf("identity setup: %d %s", rec.Code, rec.Body.String())
	}
	tok := f.token("owner@example.com")
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfPublicClient, nil, tunnelHeaders(tok)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("identity from an untrusted peer with copied headers = %d, want 401", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfLANClient, nil, map[string]string{accessTokenHeader: tok}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("identity from a local peer that only sends the token = %d, want 401", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfTunnelPeer, nil, map[string]string{accessTokenHeader: tok}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("identity from the tunnel address without Cloudflare's headers = %d, want 401", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfTunnelPeer, nil, tunnelHeaders(tok)); rec.Code != http.StatusOK {
		t.Fatalf("identity through the tunnel = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func (f *cfFixture) enableIdentity(mapJSON string) {
	f.t.Helper()
	f.trustTunnelPeer()
	body := `{"team_name":"` + testAccessTeam + `","audience":"` + testAccessAudience + `","identity_login":true,"identity_map":` + mapJSON + `}`
	if rec := f.patch(body, cfLoopback, nil); rec.Code != http.StatusOK {
		f.t.Fatalf("identity setup: %d %s", rec.Code, rec.Body.String())
	}
}

func (f *cfFixture) whoAmI(email string) (int, string, string) {
	rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfTunnelPeer, nil, tunnelHeaders(f.token(email)))
	if rec.Code != http.StatusOK {
		return rec.Code, "", ""
	}
	var me struct {
		Username   string `json:"username"`
		Role       string `json:"role"`
		AuthMethod string `json:"auth_method"`
		User       *struct {
			Username string `json:"username"`
			Role     string `json:"role"`
		} `json:"user"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &me)
	if me.User != nil {
		return rec.Code, me.User.Username, me.User.Role
	}
	return rec.Code, me.Username, me.Role
}

func TestIdentitySignInMapsOnlyTheAddressesTheOwnerChose(t *testing.T) {
	f := newCloudflareFixture(t)
	f.enableIdentity(`[{"email":"Mum@Example.com","user_id":` + jsonInt(f.ids["member"]) + `},{"email":"kid@example.com","user_id":` + jsonInt(f.ids["kid"]) + `}]`)

	if code, name, role := f.whoAmI("mum@example.com"); code != http.StatusOK || name != "memberone" || role != "member" {
		t.Fatalf("mapped member = %d %q %q", code, name, role)
	}
	if code, name, role := f.whoAmI("MUM@EXAMPLE.COM"); code != http.StatusOK || name != "memberone" || role != "member" {
		t.Fatalf("ASCII case difference must still match the mapped member: %d %q %q", code, name, role)
	}
	if code, _, role := f.whoAmI("kid@example.com"); code != http.StatusOK || role != "kid" {
		t.Fatalf("mapped kid = %d %q", code, role)
	}

	for _, email := range []string{
		"stranger@example.com",         // not mapped
		"owner@example.com",            // the owner's address was never mapped by the owner
		"owner",                        // an account name is not an address
		"mum+owner@example.com",        // plus-addressing is a different address
		"mum@example.com.evil.example", // suffix trick
		"m.um@example.com",             // dots are literal
		"mum@examplе.com",              // Cyrillic look-alike letter
		"muｍ@example.com",              // full-width letter
		"Kid@example.com",              // Kelvin sign folds to "k" under Unicode case folding
		"mum@example.com\u0000",        // trailing NUL
		" mum@example.com",             // leading space
		"mum@example.com\n",            // trailing newline
		"",                             // service tokens carry no address
		"mum@example.com,kid@example.com",
	} {
		if code, name, _ := f.whoAmI(email); code != http.StatusUnauthorized {
			t.Errorf("token address %q signed in as %q (%d), want 401", email, name, code)
		}
	}

	// Mapped visitors keep exactly their account's rights.
	hdr := tunnelHeaders(f.token("mum@example.com"))
	if rec := f.do(http.MethodGet, "/api/v1/system/cloudflare", "", cfTunnelPeer, nil, hdr); rec.Code != http.StatusForbidden {
		t.Fatalf("mapped member on an owner route = %d, want 403", rec.Code)
	}
	if rec := f.do(http.MethodPatch, "/api/v1/system/cloudflare", `{"identity_map":[{"email":"mum@example.com","user_id":`+jsonInt(f.ids["owner"])+`}]}`, cfTunnelPeer, nil, hdr); rec.Code != http.StatusForbidden {
		t.Fatalf("mapped member re-mapping herself to the owner = %d, want 403", rec.Code)
	}
	if got := f.s.cloudflare.config().IdentityMap[0].UserID; got != f.ids["member"] {
		t.Fatalf("mapping changed to user %d", got)
	}
}

func TestIdentitySignInNeverReachesTheOwnerUnlessTheOwnerMappedIt(t *testing.T) {
	f := newCloudflareFixture(t)
	f.enableIdentity(`[{"email":"mum@example.com","user_id":` + jsonInt(f.ids["member"]) + `}]`)
	ctx := context.Background()

	// The member putting the owner's name or address on her own account changes nothing.
	ownerMail := "owner@example.com"
	if err := f.s.auth.UpdateHouseholdUser(ctx, f.ids["member"], auth.UpdateUserInput{Email: &ownerMail}); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := f.whoAmI("owner@example.com"); code != http.StatusUnauthorized {
		t.Fatalf("unmapped owner address signed in: %d", code)
	}
	if code, _, role := f.whoAmI("mum@example.com"); code != http.StatusOK || role != "member" {
		t.Fatalf("member mapping = %d %q", code, role)
	}

	// Only the owner can map an address to the owner account, and then it works.
	f.enableIdentity(`[{"email":"me@example.com","user_id":` + jsonInt(f.ids["owner"]) + `},{"email":"mum@example.com","user_id":` + jsonInt(f.ids["member"]) + `}]`)
	if code, name, role := f.whoAmI("me@example.com"); code != http.StatusOK || name != "owner" || role != "owner" {
		t.Fatalf("owner mapping set by the owner = %d %q %q", code, name, role)
	}

	// A disabled account gets nothing.
	disabled := true
	if err := f.s.auth.UpdateHouseholdUser(ctx, f.ids["member"], auth.UpdateUserInput{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := f.whoAmI("mum@example.com"); code != http.StatusUnauthorized {
		t.Fatalf("disabled account signed in: %d", code)
	}

	// A deleted account's mapping must not carry over to whoever is created next.
	if err := f.s.auth.DeleteHouseholdUser(ctx, f.ids["member"]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "newcomer", Password: "householdpass1", Role: "member"}); err != nil {
		t.Fatal(err)
	}
	if code, name, _ := f.whoAmI("mum@example.com"); code != http.StatusUnauthorized {
		t.Fatalf("stale mapping signed in as %q", name)
	}

	// Switching identity sign-in off stops it at once.
	if rec := f.patch(`{"identity_login":false}`, cfLoopback, nil); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	if code, _, _ := f.whoAmI("me@example.com"); code != http.StatusUnauthorized {
		t.Fatalf("identity sign-in still active after being switched off: %d", code)
	}
}

func TestServiceTokenWithoutAddressNeverSignsAnyoneIn(t *testing.T) {
	f := newCloudflareFixture(t)
	f.enableIdentity(`[{"email":"me@example.com","user_id":` + jsonInt(f.ids["owner"]) + `}]`)
	keyA, _, _ := accessTestKeys(t)
	claims := accessClaimsAt(f.clock.now(), "")
	delete(claims, "email")
	claims["sub"] = ""
	claims["common_name"] = "0123456789abcdef0123456789abcdef.access"
	hdr := tunnelHeaders(signAccessToken(t, keyA, "kid-a", claims))
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfTunnelPeer, nil, hdr); rec.Code != http.StatusUnauthorized {
		t.Fatalf("service token signed someone in: %d %s", rec.Code, rec.Body.String())
	}
	f.requireToken("")
	if rec := f.do(http.MethodGet, "/api/v1/health", "", cfTunnelPeer, nil, hdr); rec.Code != http.StatusOK {
		t.Fatalf("service token must pass the gate: %d", rec.Code)
	}
}

func TestTurningARequirementOnNeedsProofThatTheOwnerStillGetsIn(t *testing.T) {
	f := newCloudflareFixture(t)
	f.trustTunnelPeer()
	on := `{"team_name":"` + testAccessTeam + `","audience":"` + testAccessAudience + `","require_access_token":true}`

	// From another device on the local network: no proof that the Cloudflare path works.
	rec := f.patch(on, cfLANClient, nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "proof_token_missing") {
		t.Fatalf("enable from a LAN device = %d %s, want 409 proof_token_missing", rec.Code, rec.Body.String())
	}
	// Through the tunnel but the sign-in screen is not in front of this address yet.
	if rec := f.patch(on, cfTunnelPeer, tunnelHeaders("")); rec.Code != http.StatusConflict {
		t.Fatalf("enable through the tunnel without a token = %d, want 409", rec.Code)
	}
	// Through the tunnel with a token for another application (wrong audience tag pasted).
	wrongAud := strings.Replace(on, testAccessAudience, strings.Repeat("cd", 32), 1)
	rec = f.patch(wrongAud, cfTunnelPeer, tunnelHeaders(f.token("owner@example.com")))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "proof_token_audience") {
		t.Fatalf("enable with the wrong audience tag = %d %s, want 409 proof_token_audience", rec.Code, rec.Body.String())
	}
	// A loopback peer behind a proxy on the same machine is not "the same machine".
	if rec := f.patch(on, cfLoopback, map[string]string{"X-Forwarded-For": "203.0.113.9"}); rec.Code != http.StatusConflict {
		t.Fatalf("enable from loopback with proxy headers = %d, want 409", rec.Code)
	}
	if rec := f.patch(on, cfLoopback, map[string]string{"Host": "vibarr.example.com"}); rec.Code != http.StatusConflict {
		t.Fatalf("enable from loopback under an outside host name = %d, want 409", rec.Code)
	}
	if f.s.cloudflare.config().RequireAccessToken {
		t.Fatal("a refused request turned the requirement on")
	}

	// Through the tunnel with a valid token: the path is proven, it turns on.
	if rec := f.patch(on, cfTunnelPeer, tunnelHeaders(f.token("owner@example.com"))); rec.Code != http.StatusOK {
		t.Fatalf("enable through the tunnel with a valid token = %d %s", rec.Code, rec.Body.String())
	}
	if !f.s.cloudflare.config().RequireAccessToken {
		t.Fatal("requirement not on")
	}

	// Changing the application while the requirement is on needs fresh proof too.
	swap := `{"audience":"` + strings.Repeat("ef", 32) + `"}`
	if rec := f.patch(swap, cfTunnelPeer, tunnelHeaders(f.token("owner@example.com"))); rec.Code != http.StatusConflict {
		t.Fatalf("swap the audience tag under an active requirement = %d, want 409", rec.Code)
	}
	// Turning it off never needs proof, and works from the local network.
	if rec := f.patch(`{"require_access_token":false}`, cfLANClient, nil); rec.Code != http.StatusOK {
		t.Fatalf("turn off from the LAN = %d %s", rec.Code, rec.Body.String())
	}
	// From the machine itself it can be turned on without a token.
	if rec := f.patch(on, cfLoopback, nil); rec.Code != http.StatusOK {
		t.Fatalf("enable from the same machine = %d %s", rec.Code, rec.Body.String())
	}
}

func newServerWithStoredCloudflare(t *testing.T, cfg CloudflareConfig) *Server {
	t.Helper()
	seed := newInternalTestServer(t)
	if err := seed.saveHostingSetting(context.Background(), cloudflareSettingsKey, cfg); err != nil {
		t.Fatal(err)
	}
	return NewServer(seed.cfg, seed.db, seed.auth, seed.events, seed.jobs)
}

func TestEscapeHatchEnvironmentVariableSwitchesTheRequirementsOffAtStart(t *testing.T) {
	stored := CloudflareConfig{
		Setup: cfSetupProxied, PublicHost: cfPublicHost, TeamName: testAccessTeam, Audience: testAccessAudience,
		RequireAccessToken: true, OnlyViaCloudflare: true, IdentityLogin: true,
		IdentityMap: []CloudflareIdentity{{Email: "me@example.com", UserID: 1, Username: "owner"}},
	}

	locked := newServerWithStoredCloudflare(t, stored)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req.RemoteAddr = cfPublicClient
	rec := httptest.NewRecorder()
	locked.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("stored requirement without the escape hatch = %d, want 403", rec.Code)
	}

	t.Setenv(cloudflareDisableEnv, "1")
	open := newServerWithStoredCloudflare(t, stored)
	rec = httptest.NewRecorder()
	open.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("with %s=1 a public request = %d, want 200", cloudflareDisableEnv, rec.Code)
	}
	if !open.cloudflare.disabled || !open.cloudflare.config().RequireAccessToken {
		t.Fatal("the escape hatch must leave the saved settings in place and only stop enforcing them")
	}
	// The hatch also stops identity sign-in, so the owner signs in with the Vibarr password.
	if u := open.cloudflareIdentity(req); u != nil {
		t.Fatalf("identity sign-in still active under the escape hatch: %+v", u)
	}
	// It cannot be triggered by a request: a header or query with the same name does nothing.
	t.Setenv(cloudflareDisableEnv, "")
	relocked := newServerWithStoredCloudflare(t, stored)
	remote := httptest.NewRequest(http.MethodGet, "/api/v1/health?"+cloudflareDisableEnv+"=1", nil)
	remote.RemoteAddr = cfPublicClient
	remote.Header.Set(cloudflareDisableEnv, "1")
	remote.Header.Set("X-"+cloudflareDisableEnv, "1")
	rec = httptest.NewRecorder()
	relocked.Handler().ServeHTTP(rec, remote)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a request tried to trigger the escape hatch and got %d, want 403", rec.Code)
	}
}

func (f *cfFixture) useProxiedSetup() {
	f.t.Helper()
	if rec := f.patch(`{"setup":"proxied","public_host":"vibarr.example.com"}`, cfLoopback, nil); rec.Code != http.StatusOK {
		f.t.Fatalf("proxied setup: %d %s", rec.Code, rec.Body.String())
	}
}

func TestOnlyThroughCloudflareRefusesEverythingElseExceptTheLocalNetwork(t *testing.T) {
	f := newCloudflareFixture(t)
	f.useProxiedSetup()

	// Turning it on needs a request that itself comes from Cloudflare's ranges (or the same machine).
	if rec := f.patch(`{"only_via_cloudflare":true}`, cfLANClient, nil); rec.Code != http.StatusConflict {
		t.Fatalf("enable from a LAN device = %d, want 409", rec.Code)
	}
	if rec := f.patch(`{"only_via_cloudflare":true}`, cfPublicClient, tunnelHeaders("")); rec.Code != http.StatusConflict {
		t.Fatalf("enable from a public peer with copied headers = %d, want 409", rec.Code)
	}
	if rec := f.patch(`{"only_via_cloudflare":true}`, cfEdgePeer, tunnelHeaders("")); rec.Code != http.StatusOK {
		t.Fatalf("enable from a Cloudflare edge address = %d %s", rec.Code, rec.Body.String())
	}

	// Cloudflare's edge connecting straight to a forwarded port.
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfEdgePeer, f.owner, tunnelHeaders("")); rec.Code != http.StatusOK {
		t.Fatalf("request from a Cloudflare edge address = %d, want 200", rec.Code)
	}
	// Somebody who found the open port and copies Cloudflare's headers.
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfPublicClient, f.owner, tunnelHeaders("")); rec.Code != http.StatusForbidden {
		t.Fatalf("direct public request with spoofed headers = %d, want 403", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/api/v1/health", "", cfPublicClient, nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("direct public request = %d, want 403", rec.Code)
	}
	// At home, straight to Vibarr: unchanged.
	if rec := f.do(http.MethodGet, "/api/v1/auth/me", "", cfLANClient, f.owner, nil); rec.Code != http.StatusOK {
		t.Fatalf("direct local request = %d, want 200", rec.Code)
	}

	// Behind a reverse proxy on this machine: what counts is the address that connected to the proxy.
	viaProxy := func(xff ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
		req.RemoteAddr = cfLoopback
		req.Host = cfPublicHost
		req.Header.Set("CF-Ray", "8f1c2d3e4f5a6b7c-ATL")
		req.Header.Set("CF-Connecting-IP", cfVisitorIP)
		for _, line := range xff {
			req.Header.Add("X-Forwarded-For", line)
		}
		req.AddCookie(f.owner)
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		return rec
	}
	if rec := viaProxy(cfVisitorIP + ", 104.16.0.10"); rec.Code != http.StatusOK {
		t.Fatalf("proxy reached from a Cloudflare address = %d, want 200", rec.Code)
	}
	if rec := viaProxy("104.16.0.10, 203.0.113.9"); rec.Code != http.StatusForbidden {
		t.Fatalf("proxy reached directly, Cloudflare address forged on the left = %d, want 403", rec.Code)
	}
	if rec := viaProxy("104.16.0.10", "203.0.113.9"); rec.Code != http.StatusForbidden {
		t.Fatalf("forged first X-Forwarded-For line, real sender on a second line = %d, want 403", rec.Code)
	}
	if rec := viaProxy("garbage"); rec.Code != http.StatusForbidden {
		t.Fatalf("unreadable X-Forwarded-For = %d, want 403", rec.Code)
	}
	if rec := viaProxy(); rec.Code != http.StatusForbidden {
		t.Fatalf("proxy headers without any X-Forwarded-For = %d, want 403", rec.Code)
	}

	// Leaving the setup that uses the ranges switches the rule off instead of leaving it half-on.
	if rec := f.patch(`{"setup":"tunnel_docker"}`, cfLoopback, nil); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	if f.s.cloudflare.config().OnlyViaCloudflare {
		t.Fatal("\"only through Cloudflare\" stayed on after leaving the proxied setup")
	}
}

func TestProxiedSetupTrustsTheVisitorAddressOnlyFromCloudflareRanges(t *testing.T) {
	f := newCloudflareFixture(t)
	f.useProxiedSetup()
	legacy := f.s.hosting.getConfig()
	legacy.TrustCloudflare = true
	if err := f.s.hosting.apply(legacy); err != nil {
		t.Fatal(err)
	}
	visitor := func(remote string, hdr map[string]string, xff ...string) string {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		req.RemoteAddr = remote
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		for _, line := range xff {
			req.Header.Add("X-Forwarded-For", line)
		}
		return f.s.hosting.clientIP(req).String()
	}
	cf := map[string]string{"CF-Connecting-IP": cfVisitorIP, "CF-Ray": "8f1c2d3e4f5a6b7c-ATL", "X-Forwarded-Proto": "https"}

	if got := visitor(cfEdgePeer, cf); got != cfVisitorIP {
		t.Fatalf("edge peer: visitor = %s, want %s", got, cfVisitorIP)
	}
	if got := visitor(cfPublicClient, cf); got != "203.0.113.9" {
		t.Fatalf("public peer with copied headers: visitor = %s, want its own address", got)
	}
	if got := visitor(cfLoopback, cf, cfVisitorIP+", 104.16.0.10"); got != cfVisitorIP {
		t.Fatalf("trusted proxy reached from Cloudflare: visitor = %s, want %s", got, cfVisitorIP)
	}
	// Even with the older "trust CF-Connecting-IP" switch on, a visitor who reaches the proxy
	// without Cloudflare cannot choose the address Vibarr logs.
	if got := visitor(cfLoopback, cf, "203.0.113.9"); got != "203.0.113.9" {
		t.Fatalf("trusted proxy reached directly with a forged CF-Connecting-IP: visitor = %s, want 203.0.113.9", got)
	}
	if got := visitor(cfLoopback, cf, "104.16.0.10, 203.0.113.9"); got != "203.0.113.9" {
		t.Fatalf("forged Cloudflare address on the left of X-Forwarded-For: visitor = %s, want 203.0.113.9", got)
	}

	edgeReq := httptest.NewRequest(http.MethodGet, "/", nil)
	edgeReq.RemoteAddr = cfEdgePeer
	edgeReq.Header.Set("X-Forwarded-Proto", "https")
	if !f.s.hosting.shouldUseSecureCookie(edgeReq, false) {
		t.Fatal("HTTPS reported by a Cloudflare edge peer must switch on Secure cookies")
	}
	// Cloudflare's ranges are never trusted proxies: sign-in headers from an edge peer are stripped.
	if f.s.hosting.isTrustedPeer(edgeReq) {
		t.Fatal("a Cloudflare edge address was treated as a trusted proxy")
	}
}

func TestOneClickApplyAddsOnlyWhatTheSetupNeedsAndCanBeUndone(t *testing.T) {
	f := newCloudflareFixture(t)
	f.s.cloudflare.ifaceAddrs = func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
			&net.IPNet{IP: net.ParseIP("172.18.0.2"), Mask: net.CIDRMask(16, 32)},
		}, nil
	}
	before := f.s.hosting.getConfig()
	apply := func(body, remote string, hdr map[string]string) map[string]any {
		rec := f.do(http.MethodPost, "/api/v1/system/cloudflare/apply", body, remote, f.owner, hdr)
		if rec.Code != http.StatusOK {
			t.Fatalf("apply %s: %d %s", body, rec.Code, rec.Body.String())
		}
		return decodeJSON(t, rec)
	}

	// Preview from the local network: nothing is changed, and the tunnel address is still unknown.
	preview := apply(`{"setup":"tunnel_docker","public_host":"https://vibarr.example.com/","dry_run":true}`, cfLANClient, nil)
	if preview["applied"] != false || preview["peer_pending"] != true {
		t.Fatalf("preview = %v", preview)
	}
	if got := f.s.hosting.getConfig(); !slices.Equal(got.TrustedProxies, before.TrustedProxies) || len(got.TrustedOrigins) != 0 || got.TrustCloudflare {
		t.Fatalf("a preview changed the hosting settings: %+v", got)
	}

	// Applied from the local network: origin and header trust, but no proxy entry is guessed.
	apply(`{"setup":"tunnel_docker","public_host":"vibarr.example.com"}`, cfLANClient, nil)
	got := f.s.hosting.getConfig()
	if !slices.Equal(got.TrustedOrigins, []string{"https://vibarr.example.com"}) || !got.TrustCloudflare || !slices.Equal(got.TrustedProxies, before.TrustedProxies) {
		t.Fatalf("after applying locally: %+v", got)
	}

	// Applied through the tunnel: exactly the observed peer is trusted.
	out := apply(`{"setup":"tunnel_docker","public_host":"vibarr.example.com"}`, cfTunnelPeer, tunnelHeaders(""))
	if out["peer_pending"] != false {
		t.Fatalf("peer still pending after applying through the tunnel: %v", out)
	}
	got = f.s.hosting.getConfig()
	if !slices.Equal(got.TrustedProxies, []string{"127.0.0.1/32", "::1/128", "172.18.0.5/32"}) {
		t.Fatalf("trusted proxies after applying through the tunnel = %v", got.TrustedProxies)
	}
	for _, p := range f.s.hosting.prefixes {
		if p.Bits() < 16 && !p.Addr().IsLoopback() {
			t.Fatalf("apply added an over-broad trusted proxy %s", p)
		}
	}
	var saved HostingConfig
	if !readSetting(context.Background(), f.s.db.Main, hostingKey, &saved) || !slices.Contains(saved.TrustedProxies, "172.18.0.5/32") {
		t.Fatalf("applied hosting settings were not saved: %+v", saved)
	}

	// A public peer is never proposed or added, whatever headers it sends.
	apply(`{"setup":"tunnel_docker","public_host":"vibarr.example.com"}`, cfPublicClient, tunnelHeaders(""))
	if got := f.s.hosting.getConfig().TrustedProxies; len(got) != 3 {
		t.Fatalf("a public peer was added to the trusted proxies: %v", got)
	}
	// A private peer without Cloudflare's headers is not proposed either.
	apply(`{"setup":"tunnel_docker","public_host":"vibarr.example.com"}`, "172.18.0.9:1", map[string]string{"X-Forwarded-For": "203.0.113.9"})
	if got := f.s.hosting.getConfig().TrustedProxies; len(got) != 3 {
		t.Fatalf("a private peer without Cloudflare headers was added: %v", got)
	}

	// Undo removes what apply added and nothing else.
	keep := f.s.hosting.getConfig()
	keep.TrustedOrigins = append(keep.TrustedOrigins, "https://other.example.com")
	if err := f.s.hosting.apply(keep); err != nil {
		t.Fatal(err)
	}
	if rec := f.do(http.MethodPost, "/api/v1/system/cloudflare/undo", "", cfLANClient, f.owner, nil); rec.Code != http.StatusOK {
		t.Fatalf("undo: %d %s", rec.Code, rec.Body.String())
	}
	got = f.s.hosting.getConfig()
	if !slices.Equal(got.TrustedProxies, before.TrustedProxies) || got.TrustCloudflare || !slices.Equal(got.TrustedOrigins, []string{"https://other.example.com"}) {
		t.Fatalf("after undo: %+v", got)
	}
	if cfg := f.s.cloudflare.config(); cfg.Setup != "" || cfg.PublicHost != "" {
		t.Fatalf("after undo the setup is still %+v", cfg)
	}
	if rec := f.do(http.MethodPost, "/api/v1/system/cloudflare/undo", "", cfLANClient, f.owner, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("second undo = %d, want 404", rec.Code)
	}

	// The shared private network is only used when the owner asks for it.
	out = apply(`{"setup":"tunnel_docker","public_host":"vibarr.example.com","trust":"network"}`, cfTunnelPeer, tunnelHeaders(""))
	if got := f.s.hosting.getConfig().TrustedProxies; !slices.Contains(got, "172.18.0.0/16") || slices.Contains(got, "172.18.0.5/32") {
		t.Fatalf("network trust = %v (%v)", got, out)
	}

	// Undo is refused while a requirement is on.
	f.requireToken("")
	if rec := f.do(http.MethodPost, "/api/v1/system/cloudflare/undo", "", cfLoopback, f.owner, nil); rec.Code != http.StatusConflict {
		t.Fatalf("undo under an active requirement = %d, want 409", rec.Code)
	}

	for name, body := range map[string]string{
		"no setup":   `{"public_host":"vibarr.example.com"}`,
		"no host":    `{"setup":"tunnel_docker"}`,
		"bad host":   `{"setup":"tunnel_docker","public_host":"0.0.0.0/0"}`,
		"none setup": `{"setup":"none","public_host":"vibarr.example.com"}`,
	} {
		if rec := f.do(http.MethodPost, "/api/v1/system/cloudflare/apply", body, cfLoopback, f.owner, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("apply with %s = %d, want 400", name, rec.Code)
		}
	}
}

func TestProxiedApplyTrustsTheLocalProxyButNeverCloudflareRangesAsProxies(t *testing.T) {
	f := newCloudflareFixture(t)
	body := `{"setup":"proxied","public_host":"vibarr.example.com"}`
	hdr := tunnelHeaders("")
	hdr["X-Forwarded-For"] = cfVisitorIP + ", 104.16.0.10"

	// A proxy on another machine in the home network, reached from a Cloudflare address.
	rec := f.do(http.MethodPost, "/api/v1/system/cloudflare/apply", body, "192.168.1.20:40000", f.owner, hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	got := f.s.hosting.getConfig()
	if !slices.Equal(got.TrustedProxies, []string{"127.0.0.1/32", "::1/128", "192.168.1.20/32"}) {
		t.Fatalf("trusted proxies = %v", got.TrustedProxies)
	}
	if got.TrustCloudflare {
		t.Fatal("the proxied setup must rely on the range-checked visitor address, not the unconditional header switch")
	}

	// Cloudflare's edge connecting straight to Vibarr: nothing to add as a proxy.
	f2 := newCloudflareFixture(t)
	rec = f2.do(http.MethodPost, "/api/v1/system/cloudflare/apply", body, cfEdgePeer, f2.owner, tunnelHeaders(""))
	if rec.Code != http.StatusOK {
		t.Fatalf("apply from an edge peer: %d %s", rec.Code, rec.Body.String())
	}
	if got := f2.s.hosting.getConfig().TrustedProxies; len(got) != 2 {
		t.Fatalf("an edge address was added as a trusted proxy: %v", got)
	}
	if out := decodeJSON(t, rec); out["peer_pending"] != false {
		t.Fatalf("edge peer should count as the Cloudflare path: %v", out)
	}

	// A local proxy that was NOT reached from Cloudflare is not proposed.
	f3 := newCloudflareFixture(t)
	direct := tunnelHeaders("")
	direct["X-Forwarded-For"] = "104.16.0.10, 203.0.113.9"
	rec = f3.do(http.MethodPost, "/api/v1/system/cloudflare/apply", body, "192.168.1.20:40000", f3.owner, direct)
	if got := f3.s.hosting.getConfig().TrustedProxies; rec.Code != http.StatusOK || len(got) != 2 {
		t.Fatalf("a proxy reached without Cloudflare was trusted: %d %v", rec.Code, got)
	}
}

func checkLines(t *testing.T, rec *httptest.ResponseRecorder) (map[string]any, map[string]string) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("check: %d %s", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	codes := map[string]string{}
	for _, raw := range out["lines"].([]any) {
		line := raw.(map[string]any)
		codes[line["id"].(string)] = line["code"].(string)
	}
	return out, codes
}

func TestCheckMySetupSaysHowTheRequestArrivedAndNamesWhatIsWrong(t *testing.T) {
	f := newCloudflareFixture(t)
	check := func(body, remote string, hdr map[string]string) (map[string]any, map[string]string) {
		return checkLines(t, f.do(http.MethodPost, "/api/v1/system/cloudflare/check", body, remote, f.owner, hdr))
	}
	if rec := f.patch(`{"setup":"tunnel_docker","public_host":"vibarr.example.com"}`, cfLoopback, nil); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}

	out, codes := check(`{}`, cfLANClient, nil)
	if out["path"] != "local" || codes["path"] != "path_local" || codes["https"] != "https_local" || out["can_enable_token"] != false {
		t.Fatalf("opened locally: %v %v", out["path"], codes)
	}
	if out, _ := check(`{}`, cfLoopback, nil); out["path"] != "same_machine" || out["same_machine"] != true {
		t.Fatalf("opened on the machine itself: %v", out["path"])
	}

	// Through the tunnel before its address is trusted: says so and proposes the single address.
	out, codes = check(`{}`, cfTunnelPeer, tunnelHeaders(""))
	if out["path"] != "cloudflare_untrusted" || codes["visitor"] != "visitor_is_proxy" {
		t.Fatalf("untrusted tunnel: %v %v", out["path"], codes)
	}
	if s := out["suggest_trust"].(map[string]any); s["address"] != "172.18.0.5/32" {
		t.Fatalf("trust suggestion = %v", s)
	}

	f.trustTunnelPeer()
	out, codes = check(`{}`, cfTunnelPeer, tunnelHeaders(""))
	if out["path"] != "cloudflare" || codes["https"] != "https_yes" || codes["peer"] != "peer_expected" || out["visitor_ip"] != cfVisitorIP || codes["local"] == "" {
		t.Fatalf("through the tunnel: %v %v", out, codes)
	}
	if _, has := codes["token"]; has {
		t.Fatalf("no sign-in configured and no token present, yet a token line was shown: %v", codes)
	}
	plain := tunnelHeaders("")
	plain["X-Forwarded-Proto"] = "http"
	plain["CF-Visitor"] = `{"scheme":"http"}`
	if _, codes := check(`{}`, cfTunnelPeer, plain); codes["https"] != "https_no" {
		t.Fatalf("visitor on plain HTTP: %v", codes)
	}

	// A token is present but nothing is configured yet: the form values are offered, unverified.
	out, codes = check(`{}`, cfTunnelPeer, tunnelHeaders(f.token("owner@example.com")))
	tok := out["token"].(map[string]any)
	if codes["token"] != "token_detected" || tok["detected_team"] != testAccessTeam || tok["detected_audience"] != testAccessAudience || tok["valid"] != false {
		t.Fatalf("detected token: %v %v", codes, tok)
	}

	// Draft values are verified against this request before anything is saved.
	draft := `{"team_name":"` + testAccessTeam + `","audience":"` + testAccessAudience + `"}`
	out, codes = check(draft, cfTunnelPeer, tunnelHeaders(f.token("owner@example.com")))
	if codes["token"] != "token_ok" || out["can_enable_token"] != true || out["token"].(map[string]any)["email"] != "owner@example.com" {
		t.Fatalf("draft with a valid token: %v %v", codes, out["token"])
	}
	if f.s.cloudflare.config().TeamName != "" {
		t.Fatal("checking draft values saved them")
	}
	wrong := `{"team_name":"` + testAccessTeam + `","audience":"` + strings.Repeat("cd", 32) + `"}`
	if out, codes := check(wrong, cfTunnelPeer, tunnelHeaders(f.token("owner@example.com"))); codes["token"] != "token_audience" || out["can_enable_token"] != false {
		t.Fatalf("draft with the wrong audience tag: %v", codes)
	}
	if _, codes := check(draft, cfTunnelPeer, tunnelHeaders("")); codes["token"] != "token_missing" {
		t.Fatalf("through Cloudflare without a token: %v", codes)
	}
	if _, codes := check(draft, cfLANClient, nil); codes["token"] != "token_local" {
		t.Fatalf("draft checked from the local network: %v", codes)
	}
	if _, codes := check(`{"team_name":"bad name","audience":"`+testAccessAudience+`"}`, cfTunnelPeer, tunnelHeaders("")); codes["token"] != "token_input_team" {
		t.Fatalf("malformed team name: %v", codes)
	}
	f.certs.setDown(true)
	other := `{"team_name":"otherteam","audience":"` + testAccessAudience + `"}`
	if _, codes := check(other, cfTunnelPeer, tunnelHeaders(f.token("owner@example.com"))); codes["token"] != "token_keys_unavailable" {
		t.Fatalf("signing keys unreachable: %v", codes)
	}
	f.certs.setDown(false)

	// Risky ways in are named.
	if out, _ := check(`{}`, cfPublicClient, nil); out["path"] != "public_direct" {
		t.Fatalf("straight from the internet: %v", out["path"])
	}
	if out, _ := check(`{}`, cfPublicClient, tunnelHeaders("")); out["path"] != "edge_unverified" {
		t.Fatalf("public peer with copied headers: %v", out["path"])
	}
	if out, _ := check(`{}`, cfLoopback, map[string]string{"X-Forwarded-For": "203.0.113.9", "X-Forwarded-Proto": "https"}); out["path"] != "other_proxy" {
		t.Fatalf("another proxy without Cloudflare: %v", out["path"])
	}
	if out, _ := check(`{}`, cfLANClient, map[string]string{"Host": cfPublicHost}); out["path"] != "public_name_no_headers" {
		t.Fatalf("public name without any proxy headers: %v", out["path"])
	}
}

func TestProbeReportsWhatAnswersAtThePublicAddress(t *testing.T) {
	f := newCloudflareFixture(t)
	var mode string
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "ok":
			w.Header().Set("CF-Ray", "8f1c2d3e4f5a6b7c-ATL")
			_, _ = w.Write([]byte(`{"status":"ok","app":"Vibarr"}`))
		case "signin":
			w.Header().Set("CF-Ray", "8f1c2d3e4f5a6b7c-ATL")
			w.Header().Set("Location", "https://hometeam.cloudflareaccess.com/cdn-cgi/access/login/vibarr.example.com")
			w.WriteHeader(http.StatusFound)
		case "lookalike-redirect":
			w.Header().Set("CF-Ray", "8f1c2d3e4f5a6b7c-ATL")
			w.Header().Set("Location", "https://evil.example.com/hometeam.cloudflareaccess.com")
			w.WriteHeader(http.StatusFound)
		case "down":
			w.Header().Set("Server", "cloudflare")
			w.WriteHeader(http.StatusBadGateway)
		case "other":
			w.Header().Set("CF-Ray", "8f1c2d3e4f5a6b7c-ATL")
			_, _ = w.Write([]byte(`<html>another app</html>`))
		case "grey":
			_, _ = w.Write([]byte(`{"status":"ok","app":"Vibarr"}`))
		case "gate":
			w.Header().Set("CF-Ray", "8f1c2d3e4f5a6b7c-ATL")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"detail":"x","code":"cloudflare_required"}`))
		}
	}))
	defer edge.Close()
	var asked string
	noRedirect := edge.Client()
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	f.s.cloudflare.client = noRedirect
	f.s.cloudflare.probeURL = func(host, base string) string {
		asked = host + base
		return edge.URL + base + "/api/v1/health"
	}
	probe := func() string {
		rec := f.do(http.MethodPost, "/api/v1/system/cloudflare/probe", `{"public_host":"https://Vibarr.example.com/x"}`, cfLANClient, f.owner, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("probe: %d %s", rec.Code, rec.Body.String())
		}
		return decodeJSON(t, rec)["code"].(string)
	}
	for m, want := range map[string]string{
		"ok": "probe_ok", "signin": "probe_signin", "lookalike-redirect": "probe_unexpected", "down": "probe_tunnel_down",
		"other": "probe_other_app", "grey": "probe_not_cloudflare", "gate": "probe_reached_gate",
	} {
		mode = m
		if got := probe(); got != want {
			t.Errorf("%s: probe code = %s, want %s", m, got, want)
		}
	}
	if asked != cfPublicHost {
		t.Fatalf("probe asked for %q, want the normalized host", asked)
	}
	for _, bad := range []string{`{}`, `{"public_host":"127.0.0.1"}`, `{"public_host":"localhost"}`, `{"public_host":"vibarr.example.com@203.0.113.9"}`} {
		if rec := f.do(http.MethodPost, "/api/v1/system/cloudflare/probe", bad, cfLANClient, f.owner, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("probe %s = %d, want 400", bad, rec.Code)
		}
	}
}

func TestOutboundCloudflareLookupsOnlyDialPublicAddresses(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:443", "10.0.0.5:443", "192.168.1.1:443", "172.16.0.1:443", "169.254.169.254:80", "100.64.0.1:443", "[::1]:443", "[fd00::1]:443", "[fe80::1]:443", "0.0.0.0:443", "[::ffff:127.0.0.1]:443", "224.0.0.1:443"} {
		if err := checkPublicDialAddress(addr); err == nil {
			t.Errorf("dial to %s allowed", addr)
		}
	}
	for _, addr := range []string{"104.16.0.10:443", "[2606:4700::1111]:443"} {
		if err := checkPublicDialAddress(addr); err != nil {
			t.Errorf("dial to %s refused: %v", addr, err)
		}
	}
	client := newCloudflareHTTPClient()
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer local.Close()
	if resp, err := client.Get(local.URL); err == nil {
		resp.Body.Close()
		t.Fatal("the guarded client connected to a loopback server")
	}
}

func TestRangeRefreshKeepsTheOldListOnFailureAndOnlyRunsForTheProxiedSetup(t *testing.T) {
	f := newCloudflareFixture(t)
	v4, v6 := "198.51.100.0/24\n", "2001:db8:100::/48\n"
	lists := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "v6") {
			_, _ = w.Write([]byte(v6))
			return
		}
		_, _ = w.Write([]byte(v4))
	}))
	defer lists.Close()
	f.s.cloudflare.client = lists.Client()
	f.s.cloudflare.rangesV4URL = lists.URL + "/ips-v4"
	f.s.cloudflare.rangesV6URL = lists.URL + "/ips-v6"
	refresh := func() *httptest.ResponseRecorder {
		return f.do(http.MethodPost, "/api/v1/system/cloudflare/ranges/refresh", "", cfLANClient, f.owner, nil)
	}

	if rec := refresh(); rec.Code != http.StatusConflict {
		t.Fatalf("refresh without the proxied setup = %d, want 409", rec.Code)
	}
	f.useProxiedSetup()
	if rec := refresh(); rec.Code != http.StatusOK {
		t.Fatalf("refresh: %d %s", rec.Code, rec.Body.String())
	}
	_, _, ranges := f.s.cloudflare.snapshot()
	if ranges.Source != "refreshed" || ranges.Updated != "2026-12-14" || !ranges.contains(netip.MustParseAddr("198.51.100.9")) || ranges.contains(netip.MustParseAddr("104.16.0.10")) {
		t.Fatalf("refreshed ranges = %+v", ranges)
	}
	reloaded := newCloudflareState(newHostingState("", ""))
	reloaded.loadFromDB(context.Background(), f.s.db.Main)
	if _, _, r := reloaded.snapshot(); !r.contains(netip.MustParseAddr("198.51.100.9")) {
		t.Fatal("refreshed ranges were not saved")
	}

	for name, body := range map[string]string{"empty": "", "html": "<html>blocked</html>", "everything": "0.0.0.0/0\n", "private": "10.0.0.0/8\n"} {
		v4 = body
		if rec := refresh(); rec.Code != http.StatusBadGateway {
			t.Errorf("%s list: refresh = %d, want 502", name, rec.Code)
		}
		if _, _, r := f.s.cloudflare.snapshot(); !r.contains(netip.MustParseAddr("198.51.100.9")) || len(r.V4) != 1 {
			t.Fatalf("%s list replaced the working ranges: %+v", name, r)
		}
	}
	v4, v6 = "198.51.100.0/24\n", "not a range\n"
	if rec := refresh(); rec.Code != http.StatusBadGateway {
		t.Fatalf("bad IPv6 list must fail the whole refresh: %d", rec.Code)
	}
}

func TestSetupGuideCarriesAPlaceholderAndNeverATunnelToken(t *testing.T) {
	f := newCloudflareFixture(t)
	rec := f.do(http.MethodGet, "/api/v1/system/cloudflare", "", cfLANClient, f.owner, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status: %d %s", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	guide := out["guide"].(map[string]any)
	compose := guide["compose"].(string)
	if !strings.Contains(compose, "TUNNEL_TOKEN="+cloudflareTokenPlaceholder) || strings.Contains(compose, "eyJ") {
		t.Fatalf("compose block must carry the placeholder and no token:\n%s", compose)
	}
	if !strings.Contains(compose, "image: cloudflare/cloudflared") || !strings.Contains(compose, "tunnel --no-autoupdate run") {
		t.Fatalf("compose block is not a cloudflared service:\n%s", compose)
	}
	if guide["service_local"] != "http://localhost:9705" || guide["service_docker"] != "http://vibarr:9705" || guide["loopback_only"] != true {
		t.Fatalf("pre-filled service addresses = %v", guide)
	}
	if out["disable_env"] != cloudflareDisableEnv || out["disabled_by_env"] != false {
		t.Fatalf("escape hatch is not named in the status: %v", out)
	}
	ranges := out["ranges"].(map[string]any)
	if ranges["source"] != "builtin" || ranges["updated"] != cloudflareRangesSnapshotDate {
		t.Fatalf("ranges status = %v", ranges)
	}
	// The saved configuration has no field that could hold a tunnel token or any other secret.
	raw, _ := json.Marshal(f.s.cloudflare.config())
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if strings.Contains(name, "token") && name != "require_access_token" || strings.Contains(name, "secret") || strings.Contains(name, "password") {
			t.Fatalf("configuration has a secret-looking field %q", name)
		}
	}
}

func TestSavedCloudflareSettingsThatNoLongerValidateFailClosed(t *testing.T) {
	s := newServerWithStoredCloudflare(t, CloudflareConfig{TeamName: "evil.example.com/x", Audience: "zz", RequireAccessToken: true})
	if cfg := s.cloudflare.config(); !cfg.RequireAccessToken || cfg.TeamName != "" {
		t.Fatalf("expected invalid team name dropped while RequireAccessToken stays true (fail-closed): %+v", cfg)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req.RemoteAddr = cfPublicClient
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("public request with fail-closed settings = %d, want 403", rec.Code)
	}
}

func TestRefusedRequestsGetAPlainPageWithoutSetupDetails(t *testing.T) {
	f := newCloudflareFixture(t)
	f.requireToken("")
	page := f.do(http.MethodGet, "/", "", cfPublicClient, nil, nil)
	api := f.do(http.MethodGet, "/api/v1/health", "", cfPublicClient, nil, nil)
	if page.Code != http.StatusForbidden || !strings.Contains(page.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("page refusal = %d %s", page.Code, page.Header().Get("Content-Type"))
	}
	if api.Code != http.StatusForbidden || !strings.Contains(api.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("api refusal = %d %s", api.Code, api.Header().Get("Content-Type"))
	}
	for _, body := range []string{page.Body.String(), api.Body.String()} {
		for _, leak := range []string{testAccessTeam, testAccessAudience, "cloudflareaccess", "172.18.", "expired", "audience"} {
			if strings.Contains(body, leak) {
				t.Fatalf("refusal reveals %q: %s", leak, body)
			}
		}
	}
}

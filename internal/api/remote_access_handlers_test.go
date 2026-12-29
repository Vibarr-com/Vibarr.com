package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/diagnostics"
)

type remoteFixture struct {
	t     *testing.T
	s     *Server
	h     http.Handler
	owner *http.Cookie
	now   time.Time
}

func newRemoteFixture(t *testing.T) *remoteFixture {
	t.Helper()
	s := newInternalTestServer(t)
	f := &remoteFixture{t: t, s: s, h: s.Handler(), now: time.Now()}
	s.remoteAccess.now = func() time.Time { return f.now }
	ctx := context.Background()
	u, err := s.auth.CreateOwner(ctx, "owner", "ownerpass123")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := s.auth.CreateSession(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.owner = &http.Cookie{Name: "vibarr_session", Value: tok}
	return f
}

func (f *remoteFixture) origin(o string, proxies ...string) {
	f.t.Helper()
	cfg := f.s.hosting.getConfig()
	cfg.TrustedOrigins = []string{o}
	if proxies != nil {
		cfg.TrustedProxies = proxies
	}
	if err := f.s.hosting.apply(cfg); err != nil {
		f.t.Fatal(err)
	}
}

func (f *remoteFixture) visit(path, from string, hdr map[string]string) int {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.RemoteAddr = from
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, r)
	return rec.Code
}

func (f *remoteFixture) report(method string) diagnostics.RemoteAccessReport {
	f.t.Helper()
	r := httptest.NewRequest(method, "/api/v1/system/remote-access", nil)
	r.RemoteAddr = "192.168.1.50:51000"
	r.AddCookie(f.owner)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		f.t.Fatalf("%s remote-access = %d %s", method, rec.Code, rec.Body.String())
	}
	var rep diagnostics.RemoteAccessReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		f.t.Fatal(err)
	}
	return rep
}

func (f *remoteFixture) key(rep diagnostics.RemoteAccessReport, id string) string {
	for _, c := range rep.Checks {
		if c.ID == id {
			return c.DetailKey
		}
	}
	return ""
}

// leadTo makes the public name lead to srv, as DNS and a router would.
func (f *remoteFixture) leadTo(srv *httptest.Server) {
	f.s.remoteAccess.prober.Lookup = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("203.0.113.50")}}, nil
	}
	f.s.remoteAccess.prober.Client = &http.Client{Transport: &http.Transport{
		DisableKeepAlives:     true,
		ExpectContinueTimeout: 5 * time.Second,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		},
	}}
}

func TestRemoteAccessTestRunsThroughTheRealServer(t *testing.T) {
	f := newRemoteFixture(t)
	f.origin("http://tv.example.com")
	srv := httptest.NewServer(f.h)
	defer srv.Close()
	f.leadTo(srv)

	before := f.report(http.MethodGet)
	if before.CheckedAt != "" || before.PublicURL != "http://tv.example.com" || f.key(before, "self_request") != "self_request_not_tested" {
		t.Errorf("before any test: %+v", before)
	}
	rep := f.report(http.MethodPost)
	want := map[string]string{
		"dns": "dns_ok", "self_request": "self_request_ok", "trusted_proxy": "trusted_proxy_none",
		"forwarded_headers": "forwarded_headers_none_needed", "websocket": "websocket_ok",
		"range": "range_ok", "upload_limit": "upload_limit_ok", "outside_evidence": "outside_evidence_none",
	}
	for id, key := range want {
		if got := f.key(rep, id); got != key {
			t.Errorf("%s = %s, want %s", id, got, key)
		}
	}
	if rep.State != "unknown" || rep.CheckedAt == "" {
		t.Errorf("state=%s checked_at=%q, want unknown without proof from outside", rep.State, rep.CheckedAt)
	}
	if f.visit("/api/v1/health", "198.51.100.7:4000", nil) != http.StatusOK {
		t.Fatal("health refused")
	}
	if after := f.report(http.MethodGet); after.State != "reachable" || after.CheckedAt != rep.CheckedAt {
		t.Errorf("after a visit from outside: state=%s checked_at=%q", after.State, after.CheckedAt)
	}
}

func TestRemoteAccessTestNamesTheProxyToTrust(t *testing.T) {
	f := newRemoteFixture(t)
	f.origin("http://tv.example.com", "10.9.9.9")
	app := httptest.NewServer(f.h)
	defer app.Close()
	target, _ := url.Parse(app.URL)
	proxy := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(target)
		p.SetXForwarded()
	}})
	defer proxy.Close()
	f.leadTo(proxy)

	rep := f.report(http.MethodPost)
	if got := f.key(rep, "trusted_proxy"); got != "trusted_proxy_missing" {
		t.Errorf("trusted_proxy = %s", got)
	}
	if got := f.key(rep, "forwarded_headers"); got != "forwarded_headers_host_changed" {
		t.Errorf("forwarded_headers = %s", got)
	}
	f.origin("http://tv.example.com", "127.0.0.1")
	if got := f.key(f.report(http.MethodGet), "trusted_proxy"); got != "trusted_proxy_ok" {
		t.Errorf("after trusting it: trusted_proxy = %s", got)
	}
}

func TestRemoteAccessCountsOnlyVisitsFromOutside(t *testing.T) {
	proxied := map[string]string{"X-Forwarded-For": "198.51.100.7", "X-Forwarded-Proto": "https"}
	cases := []struct {
		name, path, from string
		hdr              map[string]string
		want             string
	}{
		{"home device", "/api/v1/health", "192.168.1.50:4000", nil, ""},
		{"private VPN device", "/api/v1/health", "100.80.1.2:4000", nil, ""},
		{"straight from the internet", "/api/v1/health", "198.51.100.7:4000", nil, "api"},
		{"through a trusted proxy", "/", "127.0.0.1:4000", proxied, "page"},
		{"claimed by an untrusted sender", "/api/v1/health", "192.168.1.50:4000", proxied, ""},
		{"refused request", "/api/v1/system/hosting", "198.51.100.7:4000", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRemoteFixture(t)
			f.visit(tc.path, tc.from, tc.hdr)
			if got := f.s.remoteAccess.visit.Kind; got != tc.want {
				t.Errorf("kind = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRemoteAccessIgnoresTheHomesOwnPublicAddress(t *testing.T) {
	f := newRemoteFixture(t)
	f.origin("http://tv.example.com")
	srv := httptest.NewServer(f.h)
	defer srv.Close()
	f.leadTo(srv)

	f.visit("/api/v1/health", "203.0.113.50:4000", nil)
	if rep := f.report(http.MethodPost); rep.State == "reachable" || f.key(rep, "outside_evidence") != "outside_evidence_none" {
		t.Errorf("a request the router sent straight back counted as outside: %+v", rep)
	}
	f.now = f.now.Add(2 * time.Minute)
	f.visit("/api/v1/health", "203.0.113.50:4000", nil)
	if rep := f.report(http.MethodGet); rep.State == "reachable" {
		t.Error("the home's own address counted as outside after the test")
	}
}

func TestRemoteAccessKeepsTheLastVisitWithoutItsAddress(t *testing.T) {
	f := newRemoteFixture(t)
	f.visit("/api/v1/health", "198.51.100.7:4000", nil)
	body, _ := json.Marshal(f.report(http.MethodPost))
	var saved string
	if err := f.s.db.Main.QueryRow("SELECT value_json FROM settings WHERE namespace = 'hosting' AND key = ?", remoteVisitSettingsKey).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(saved+string(body), "198.51.100") {
		t.Errorf("the visitor's address was kept: %s %s", saved, body)
	}
	if !strings.Contains(saved, `"kind":"api"`) {
		t.Errorf("saved visit = %s", saved)
	}
}

func TestRemoteSelfTestPathRevealsNothing(t *testing.T) {
	f := newRemoteFixture(t)
	get := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = "198.51.100.7:4000"
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, r)
		return rec
	}
	guess, missing := get(diagnostics.RemoteSelfTestPath+strings.Repeat("ab", 32)), get("/api/v1/no-such-path")
	if guess.Code != http.StatusNotFound || guess.Body.String() != missing.Body.String() {
		t.Errorf("guessed marker: %d %q, a missing path: %d %q", guess.Code, guess.Body.String(), missing.Code, missing.Body.String())
	}
}

func TestRemoteAccessTestIsSharedEvenWhenSlowOrAbandoned(t *testing.T) {
	f := newRemoteFixture(t)
	f.origin("http://tv.example.com")
	runs := 0
	f.s.remoteAccess.prober.Lookup = func(ctx context.Context, _ string) ([]net.IPAddr, error) {
		if err := ctx.Err(); err != nil {
			t.Errorf("the test stopped with the page: %v", err)
		}
		runs++
		f.now = f.now.Add(20 * time.Second)
		return nil, &net.DNSError{IsNotFound: true}
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	f.s.handleRunRemoteAccess(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil).WithContext(gone))
	if rep := f.report(http.MethodPost); runs != 1 || f.key(rep, "dns") != "dns_not_found" {
		t.Errorf("runs = %d, dns = %s, want the first result shared", runs, f.key(rep, "dns"))
	}
	f.now = f.now.Add(remoteResultReuse)
	if f.report(http.MethodPost); runs != 2 {
		t.Errorf("runs = %d after the wait, want 2", runs)
	}
}

func TestRemotePublicURLChoice(t *testing.T) {
	f := newRemoteFixture(t)
	if got := f.s.remotePublicURL(context.Background()); got != "" {
		t.Errorf("nothing entered: %q", got)
	}
	cfg := f.s.hosting.getConfig()
	cfg.BaseURL, cfg.TrustedOrigins = "/tv", []string{"http://192.168.1.20:9705", "https://tv.example.com"}
	if err := f.s.hosting.apply(cfg); err != nil {
		t.Fatal(err)
	}
	if got := f.s.remotePublicURL(context.Background()); got != "https://tv.example.com/tv" {
		t.Errorf("trusted origin: %q", got)
	}
	f.s.cloudflare.setConfig(CloudflareConfig{Setup: cfSetupTunnelHost, PublicHost: "home.example.org"})
	if got := f.s.remotePublicURL(context.Background()); got != "https://home.example.org/tv" || !f.s.usesSecureTunnel() {
		t.Errorf("tunnel address: %q", got)
	}
}

// throughCloudflare is a visit that a tunnel on this machine hands over.
func (f *remoteFixture) throughCloudflare(visitor string) {
	f.t.Helper()
	if code := f.visit("/api/v1/health", "127.0.0.1:4000", map[string]string{
		"CF-Ray": "0a1b2c3d4e5f-ABC", "CF-Connecting-IP": visitor, "X-Forwarded-For": visitor, "X-Forwarded-Proto": "https",
	}); code != http.StatusOK {
		f.t.Fatalf("visit = %d", code)
	}
}

// leadThroughCloudflare makes the self-test leave the home at the address home and come back in
// through Cloudflare.
func (f *remoteFixture) leadThroughCloudflare(home string) {
	f.t.Helper()
	app := httptest.NewServer(f.h)
	f.t.Cleanup(app.Close)
	target, _ := url.Parse(app.URL)
	edge := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(target)
		p.Out.Host = p.In.Host
		p.Out.Header.Set("CF-Ray", "0a1b2c3d4e5f-ABC")
		p.Out.Header.Set("CF-Connecting-IP", home)
		p.Out.Header.Set("X-Forwarded-For", home)
	}})
	f.t.Cleanup(edge.Close)
	f.leadTo(edge)
}

func TestRemoteAccessHomeDeviceThroughCloudflareIsNotOutside(t *testing.T) {
	const home, away = "192.0.2.77", "198.51.100.7"
	prev := localInterfaceAddrs
	t.Cleanup(func() { localInterfaceAddrs = prev })
	localInterfaceAddrs = func() ([]net.Addr, error) { return nil, nil }
	f := newRemoteFixture(t)
	f.origin("http://tv.example.com", "127.0.0.1")
	f.leadThroughCloudflare(home)
	expect := func(when, method, state, key string) {
		t.Helper()
		rep := f.report(method)
		if got := f.key(rep, "outside_evidence"); rep.State != state || got != key {
			t.Errorf("%s: state=%s, %s; want %s, %s", when, rep.State, got, state, key)
		}
	}

	f.throughCloudflare(home)
	expect("before a test nothing tells home and away apart", http.MethodGet, "unknown", "outside_evidence_unsure")
	expect("the test came from home as well", http.MethodPost, "unknown", "outside_evidence_none")
	f.now = f.now.Add(2 * time.Minute)
	f.throughCloudflare(home)
	expect("a home device after the test", http.MethodGet, "unknown", "outside_evidence_none")
	f.throughCloudflare("2001:db8:7::1")
	expect("an IPv6 device while only the home's IPv4 address is known", http.MethodGet, "unknown", "outside_evidence_unsure")
	f.throughCloudflare(away)
	expect("a visitor from elsewhere", http.MethodGet, "reachable", "outside_evidence_ok")
}

func TestRemoteAccessTestSettlesAnEarlierVisitThroughCloudflare(t *testing.T) {
	f := newRemoteFixture(t)
	f.origin("http://tv.example.com", "127.0.0.1")
	f.leadThroughCloudflare("192.0.2.77")
	f.throughCloudflare("198.51.100.7")
	if rep := f.report(http.MethodGet); rep.State == "reachable" {
		t.Error("a visit that may have come from home counted as proof")
	}
	if rep := f.report(http.MethodPost); rep.State != "reachable" {
		t.Errorf("state = %s after the test showed that the visit came from elsewhere", rep.State)
	}
}

// Without the proxy in the trusted list, only an address in between is known, never the visitor's.
func TestRemoteAccessCloudflareAddressIsNotAVisitor(t *testing.T) {
	f := newRemoteFixture(t)
	f.s.remoteAccess.home[homeNetworkOf(netip.MustParseAddr("192.0.2.77"))] = f.now
	f.visit("/api/v1/health", "198.51.100.20:4000", map[string]string{"CF-Ray": "0a1b2c3d4e5f-ABC", "CF-Connecting-IP": "192.0.2.77"})
	if rep := f.report(http.MethodGet); rep.State == "reachable" {
		t.Errorf("Cloudflare's own address counted as a visitor: %+v", rep)
	}
}

func TestRemoteAccessForgetsAConnectionTestSavedAsAVisit(t *testing.T) {
	for kind, want := range map[string]string{"test": "outside_evidence_none", "page": "outside_evidence_ok"} {
		f := newRemoteFixture(t)
		if err := f.s.saveHostingSetting(context.Background(), remoteVisitSettingsKey, remoteVisit{At: f.now.Add(-time.Hour), Kind: kind}); err != nil {
			t.Fatal(err)
		}
		again := &Server{db: f.s.db, auth: f.s.auth, mux: http.NewServeMux()}
		again.registerRemoteAccessRoutes()
		f.s.remoteAccess = again.remoteAccess
		if got := f.key(f.report(http.MethodGet), "outside_evidence"); got != want {
			t.Errorf("saved %q: %s, want %s", kind, got, want)
		}
	}
}

// A video that plays through Cloudflare asks many times; only the first request a minute is watched.
func TestRemoteAccessWatchesAnUnplacedDeviceOnceAMinute(t *testing.T) {
	f := newRemoteFixture(t)
	f.origin("http://tv.example.com", "127.0.0.1")
	prev := localInterfaceAddrs
	t.Cleanup(func() { localInterfaceAddrs = prev })
	localInterfaceAddrs = func() ([]net.Addr, error) { return nil, nil }
	first := f.now
	f.throughCloudflare("192.0.2.77")
	f.now = first.Add(30 * time.Second)
	f.throughCloudflare("192.0.2.77")
	if got := f.s.remoteAccess.unsure.At; !got.Equal(first) {
		t.Errorf("the same device was noted again after 30 seconds")
	}
	f.throughCloudflare("198.51.100.7")
	if got := f.s.remoteAccess.unsure.At; !got.Equal(f.now) {
		t.Errorf("another device was not noted")
	}
}

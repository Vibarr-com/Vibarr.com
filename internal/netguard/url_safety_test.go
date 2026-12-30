package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestCheckPeerIPBlocksAllNonPublicRanges(t *testing.T) {
	alwaysBlocked := []string{
		"127.0.0.1",
		"127.255.255.254",
		"::1",
		"0.0.0.0",
		"0.1.2.3",
		"::",
		"169.254.169.254",
		"169.254.170.2",
		"169.254.1.10",
		"fe80::1",
		"fd00:ec2::254",
		"100.100.100.200",
		"168.63.129.16",
		"224.0.0.1",
		"ff02::1",
		"198.18.0.1",
		"192.0.0.1",
		"240.0.0.1",
		"255.255.255.255",
		"2002:c0a8:0101::1",
		"2001::1",
		"fec0::1",
		"64:ff9b::169.254.169.254",
		"64:ff9b::127.0.0.1",
		"64:ff9b:1::169.254.169.254",
		"::ffff:169.254.169.254",
		"::ffff:0:127.0.0.1",
		"::169.254.169.254",
	}
	for _, raw := range alwaysBlocked {
		addr := netip.MustParseAddr(raw)
		if err := CheckPeerIP(addr, false, false, false); err == nil {
			t.Errorf("CheckPeerIP(%q, public) succeeded, want blocked", raw)
		}
		if err := CheckPeerIP(addr, true, false, false); err == nil {
			t.Errorf("CheckPeerIP(%q, allowPrivate=true) succeeded, want permanently blocked", raw)
		}
	}

	privateOnly := []string{
		"10.0.0.1",
		"172.16.5.4",
		"172.31.255.254",
		"192.168.1.50",
		"100.64.0.1",
		"100.127.255.254",
		"fd12:3456:789a::1",
		"64:ff9b::192.168.1.50",
	}
	for _, raw := range privateOnly {
		addr := netip.MustParseAddr(raw)
		if err := CheckPublicIP(addr); err == nil {
			t.Errorf("CheckPublicIP(%q) succeeded, want blocked", raw)
		}
		if err := CheckPeerIP(addr, true, true, false); err != nil {
			t.Errorf("CheckPeerIP(%q, allowPrivate=true) failed: %v", raw, err)
		}
	}

	publicOK := []string{
		"1.1.1.1",
		"8.8.8.8",
		"93.184.216.34",
		"2606:4700:4700::1111",
	}
	for _, raw := range publicOK {
		addr := netip.MustParseAddr(raw)
		if err := CheckPublicIP(addr); err != nil {
			t.Errorf("CheckPublicIP(%q) failed: %v", raw, err)
		}
		if err := CheckPeerIP(addr, true, true, false); err == nil {
			t.Errorf("CheckPeerIP(%q, requirePrivateForHTTP=true) succeeded, want blocked", raw)
		}
	}
}

func TestValidatePublicHTTPSURL(t *testing.T) {
	bad := []string{
		"",
		"http://example.com/feed.xml",
		"ftp://example.com/feed.xml",
		"javascript:alert(1)",
		"https://user:pass@example.com/feed.xml",
		"https://token@example.com/feed.xml",
		"https://localhost/feed.xml",
		"https://sub.localhost/feed.xml",
		"https://nas.local/feed.xml",
		"https://service.internal/feed.xml",
		"https://metadata.google.internal/computeMetadata/v1/",
		"https://127.0.0.1/feed.xml",
		"https://10.1.2.3/feed.xml",
		"https://192.168.1.20/feed.xml",
		"https://100.64.1.2/feed.xml",
		"https://100.100.100.200/latest/meta-data/",
		"https://169.254.169.254/latest/meta-data/",
		"https://[fd00:ec2::254]/latest/meta-data/",
		"https://[64:ff9b::169.254.169.254]/feed.xml",
		"https://example.com/feed.xml#frag",
		"https://example.com/feed\n.xml",
		"https://example.com/" + strings.Repeat("a", 1024),
	}
	for _, raw := range bad {
		if _, err := ValidatePublicHTTPSURL(raw, 1024); err == nil {
			t.Errorf("ValidatePublicHTTPSURL(%q) succeeded, want error", raw)
		}
	}

	good := []string{
		"https://vibarr.com/version.json",
		"https://www.imdb.com/user/ur12345678/watchlist",
		"https://letterboxd.com/member/rss/",
	}
	for _, raw := range good {
		if _, err := ValidatePublicHTTPSURL(raw, 1024); err != nil {
			t.Errorf("ValidatePublicHTTPSURL(%q) failed: %v", raw, err)
		}
	}
}

func TestDialTimeDNSRebindingAndRedirectGuards(t *testing.T) {
	// 1. Verify DNS rebinding to private/IMDS IP is caught at dial time.
	rebindClient := NewHTTPClient(ClientConfig{
		Timeout:      5 * time.Second,
		HTTPSOnly:    true,
		MaxRedirects: 3,
		LookupIPAddr: func(ctx context.Context, host string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
		},
	})
	_, err := rebindClient.Get("https://rebind.example.com/feed.xml")
	if err == nil || !errors.Is(err, ErrUnsafeURL) {
		t.Fatalf("expected ErrUnsafeURL on DNS rebinding to IMDS, got %v", err)
	}

	// 2. Verify HTTPS -> HTTP downgrade on redirect is blocked.
	httpHop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer httpHop.Close()

	tlsOrigin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/downgrade":
			http.Redirect(w, r, httpHop.URL+"/plain", http.StatusFound)
		case "/hop1":
			http.Redirect(w, r, "/hop2", http.StatusFound)
		case "/hop2":
			http.Redirect(w, r, "/hop3", http.StatusFound)
		case "/hop3":
			http.Redirect(w, r, "/hop4", http.StatusFound)
		case "/hop4":
			http.Redirect(w, r, "/hop5", http.StatusFound)
		case "/hop5":
			w.WriteHeader(http.StatusOK)
		case "/ok3":
			http.Redirect(w, r, "/ok3-b", http.StatusFound)
		case "/ok3-b":
			http.Redirect(w, r, "/ok3-c", http.StatusFound)
		case "/ok3-c":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/final":
			_, _ = w.Write([]byte("reached"))
		case "/to-imds":
			http.Redirect(w, r, "https://imds-hop.example.com/secret", http.StatusFound)
		}
	}))
	defer tlsOrigin.Close()

	// Clone the TLS test server's RootCAs onto a guarded transport so TLS handshake succeeds locally,
	// while AllowLoopback=true permits only the local test listener and still blocks IMDS/RFC1918.
	client := NewHTTPClient(ClientConfig{
		Timeout:       5 * time.Second,
		AllowLoopback: true,
		HTTPSOnly:     true,
		MaxRedirects:  3,
		LookupIPAddr: func(ctx context.Context, host string) ([]net.IPAddr, error) {
			if host == "imds-hop.example.com" {
				return []net.IPAddr{{IP: net.ParseIP("100.100.100.200")}}, nil
			}
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		},
	})
	client.Transport.(*http.Transport).TLSClientConfig = tlsOrigin.Client().Transport.(*http.Transport).TLSClientConfig

	// Downgrade https -> http must fail even when AllowLoopback=true!
	if _, err := client.Get(tlsOrigin.URL + "/downgrade"); err == nil || !errors.Is(err, ErrUnsafeURL) {
		t.Fatalf("expected ErrUnsafeURL on https->http redirect downgrade, got %v", err)
	}

	// 4 hops (> MaxRedirects=3) must fail.
	if _, err := client.Get(tlsOrigin.URL + "/hop1"); err == nil || !errors.Is(err, ErrUnsafeURL) {
		t.Fatalf("expected ErrUnsafeURL when exceeding MaxRedirects=3, got %v", err)
	}

	// Exactly 3 HTTPS hops must succeed.
	resp, err := client.Get(tlsOrigin.URL + "/ok3")
	if err != nil {
		t.Fatalf("expected 3 HTTPS redirect hops to succeed, got %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	// Redirect hop resolving to blocked IMDS/private IP must fail at dial time.
	if _, err := client.Get(tlsOrigin.URL + "/to-imds"); err == nil || !errors.Is(err, ErrUnsafeURL) {
		t.Fatalf("expected ErrUnsafeURL on redirect hop resolving to 100.100.100.200, got %v", err)
	}
}

func TestPublicHTTPClientDisablesProxyAndPoolsTransports(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")

	c1 := NewPublicHTTPClient(8*time.Second, 2)
	c2 := NewPublicHTTPClient(8*time.Second, 3)
	tr, ok := c1.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", c1.Transport)
	}
	if tr.Proxy != nil {
		t.Fatal("expected Transport.Proxy == nil so environment proxy variables cannot bypass dial guard")
	}
	if c1.Transport != c2.Transport {
		t.Fatal("expected pooled transport reuse for identical dial/header policy")
	}
}

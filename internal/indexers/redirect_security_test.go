package indexers

import (
	"net/http"
	"net/url"
	"testing"
)

func TestIndexerRedirectStripsXApiKeyCookieAndSensitiveQueryParams(t *testing.T) {
	hc := newIndexerHTTPClient()
	origReq, _ := http.NewRequest(http.MethodGet, "https://indexer.example/api?t=search&apikey=s3cret&passkey=pk99&token=tk88", nil)
	nextReq, _ := http.NewRequest(http.MethodGet, "https://cdn.other.example/dl?apikey=s3cret&passkey=pk99&token=tk88&id=42", nil)
	nextReq.Header.Set("X-Api-Key", "header-secret")
	nextReq.Header.Set("Authorization", "Bearer header-auth")
	nextReq.Header.Set("Cookie", "sid=cookie-secret")

	if err := hc.CheckRedirect(nextReq, []*http.Request{origReq}); err != nil {
		t.Fatalf("public-to-public cross-host redirect should be allowed with secrets stripped: %v", err)
	}
	if got := nextReq.Header.Get("X-Api-Key"); got != "" {
		t.Errorf("X-Api-Key leaked on cross-host redirect: %q", got)
	}
	if got := nextReq.Header.Get("Authorization"); got != "" {
		t.Errorf("Authorization leaked on cross-host redirect: %q", got)
	}
	if got := nextReq.Header.Get("Cookie"); got != "" {
		t.Errorf("Cookie leaked on cross-host redirect: %q", got)
	}
	q := nextReq.URL.Query()
	for _, k := range []string{"apikey", "passkey", "token"} {
		if q.Get(k) != "" {
			t.Errorf("query parameter %q leaked on cross-host redirect: %q", k, q.Get(k))
		}
	}
	if q.Get("id") != "42" {
		t.Errorf("non-secret query param id was lost: %q", q.Get("id"))
	}
}

func TestIndexerRedirectBlocksPublicToPrivateAndLANToLoopback(t *testing.T) {
	hc := newIndexerHTTPClient()

	cases := []struct {
		name string
		from string
		to   string
	}{
		{"public to loopback IPv4", "https://203.0.113.10/api", "https://127.0.0.1:9705/api/v1/settings"},
		{"public to loopback IPv6", "https://203.0.113.10/api", "https://[::1]:9705/api/v1/settings"},
		{"public to RFC1918 LAN", "https://203.0.113.10/api", "https://192.168.1.1/admin"},
		{"public to 10.x LAN", "https://203.0.113.10/api", "https://10.0.0.50:8080/status"},
		{"LAN to loopback", "http://192.168.1.50:9696/api", "http://127.0.0.1:9705/api/v1/settings"},
		{"LAN to IPv6 loopback", "http://192.168.1.50:9696/api", "http://[::1]:9705/api/v1/settings"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			origURL, _ := url.Parse(tc.from)
			nextURL, _ := url.Parse(tc.to)
			origReq := &http.Request{URL: origURL, Header: http.Header{}}
			nextReq := &http.Request{URL: nextURL, Header: http.Header{}}
			if err := hc.CheckRedirect(nextReq, []*http.Request{origReq}); err == nil {
				t.Fatalf("expected redirect %s -> %s to be blocked, got nil", tc.from, tc.to)
			}
		})
	}

	// Same-LAN and loopback-to-loopback redirects must remain allowed for local Prowlarr/Jackett.
	allowed := []struct {
		name string
		from string
		to   string
	}{
		{"LAN to LAN", "http://192.168.1.50:9696/api", "http://192.168.1.50:9696/v2/api"},
		{"loopback to loopback", "http://127.0.0.1:9696/api", "http://127.0.0.1:9696/v2/api"},
		{"LAN to public CDN", "http://192.168.1.50:9696/api", "https://198.51.100.20/file.nzb"},
	}
	for _, tc := range allowed {
		t.Run(tc.name, func(t *testing.T) {
			origURL, _ := url.Parse(tc.from)
			nextURL, _ := url.Parse(tc.to)
			origReq := &http.Request{URL: origURL, Header: http.Header{}}
			nextReq := &http.Request{URL: nextURL, Header: http.Header{}}
			if err := hc.CheckRedirect(nextReq, []*http.Request{origReq}); err != nil {
				t.Fatalf("expected redirect %s -> %s to be allowed, got: %v", tc.from, tc.to, err)
			}
		})
	}
}

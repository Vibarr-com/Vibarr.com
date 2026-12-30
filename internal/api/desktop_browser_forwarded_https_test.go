package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDesktopBrowserSameOriginAcceptsEveryForwardedHTTPSForm(t *testing.T) {
	f := newCloudflareFixture(t)
	f.useProxiedSetup()

	cases := []struct {
		name   string
		peer   string
		header string
		value  string
		want   bool
	}{
		{"single value", cfLoopback, "X-Forwarded-Proto", "https", true},
		{"list of hops", cfLoopback, "X-Forwarded-Proto", "https, http", true},
		{"ssl flag", cfLoopback, "X-Forwarded-Ssl", "on", true},
		{"standard header", cfLoopback, "Forwarded", "host=media.example.com;proto=https", true},
		{"cloudflare edge", cfEdgePeer, "X-Forwarded-Proto", "https", true},
		{"visitor reached the proxy over http", cfLoopback, "X-Forwarded-Proto", "http, https", false},
		{"untrusted sender", cfPublicClient, "X-Forwarded-Proto", "https, http", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/desktop/browser/session/ws", nil)
			req.RemoteAddr = tc.peer
			req.Host = "media.example.com"
			req.Header.Set("Origin", "https://media.example.com")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set(tc.header, tc.value)
			if got := f.s.isTrustedWSOrigin(req); got != tc.want {
				t.Fatalf("%s: %q from %s accepted = %v, want %v", tc.header, tc.value, tc.peer, got, tc.want)
			}
		})
	}
}

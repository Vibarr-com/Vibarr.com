package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A reverse proxy that adds no headers of its own looks like a device on the home network.
// A browser still names the site it is on, so a request whose browser is on some other,
// public address is not treated as a direct home-network visit.
func TestSilentProxyVisitorIsNotADirectLANRequest(t *testing.T) {
	srv := newInternalTestServer(t)
	req := func(host string, hdr map[string]string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/auth/status", nil)
		r.RemoteAddr = "10.77.66.55:41000"
		r.Host = host
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		return r
	}
	cases := []struct {
		name string
		host string
		hdr  map[string]string
		want bool
	}{
		{"plain home request", "10.77.66.5:9705", nil, true},
		{"home browser, same site origin", "10.77.66.5:9705", map[string]string{"Origin": "http://10.77.66.5:9705"}, true},
		{"home browser, same site referer", "vibarr.local:9705", map[string]string{"Referer": "http://vibarr.local:9705/settings"}, true},
		{"opaque origin", "10.77.66.5:9705", map[string]string{"Origin": "null"}, true},
		{"public site in referer behind a silent proxy", "vibarr:9705", map[string]string{"Referer": "https://media.example.com/"}, false},
		{"public site in origin behind a silent proxy", "127.0.0.1:9705", map[string]string{"Origin": "https://media.example.com"}, false},
	}
	for _, tc := range cases {
		if got := srv.isDirectLocalLANRequest(req(tc.host, tc.hdr)); got != tc.want {
			t.Errorf("%s: direct LAN = %v, want %v", tc.name, got, tc.want)
		}
	}

	// An address the owner listed as trusted is one of this server's own names.
	cfg := srv.hosting.getConfig()
	cfg.TrustedOrigins = []string{"https://media.example.com"}
	if err := srv.hosting.apply(cfg); err != nil {
		t.Fatal(err)
	}
	if !srv.isDirectLocalLANRequest(req("vibarr:9705", map[string]string{"Referer": "https://media.example.com/"})) {
		t.Error("a trusted origin in the referer must still count as a direct LAN request")
	}
}

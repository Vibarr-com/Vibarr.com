package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A forwarder that adds no headers reaches the server from a local address. Two marks still
// give it away: the old HTTP/1.0 protocol no browser speaks, and a public address as the host.
func TestHeaderlessForwarderIsNotADirectLANRequest(t *testing.T) {
	srv := newInternalTestServer(t)
	req := func(peer, host string, minor int) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/auth/status", nil)
		r.RemoteAddr = peer
		r.Host = host
		r.ProtoMinor = minor
		if minor == 0 {
			r.Proto = "HTTP/1.0"
		}
		return r
	}
	cases := []struct {
		name  string
		peer  string
		host  string
		minor int
		want  bool
	}{
		{"browser on this machine", "127.0.0.1:5555", "127.0.0.1:9705", 1, true},
		{"browser on the home network", "192.168.44.20:5555", "192.168.44.5:9705", 1, true},
		{"link-local host", "192.168.44.20:5555", "[fe80::1]:9705", 1, true},
		{"listen address typed on this machine", "127.0.0.1:5555", "0.0.0.0:9705", 1, true},
		{"HTTP/1.0 from loopback", "127.0.0.1:5555", "127.0.0.1:9705", 0, false},
		{"HTTP/1.0 from the home network", "192.168.44.20:5555", "vibarr:9705", 0, false},
		{"public address as host from loopback", "127.0.0.1:5555", "203.0.113.5:9705", 1, false},
		{"public IPv6 address as host", "192.168.44.20:5555", "[2001:db8::5]:9705", 1, false},
	}
	for _, tc := range cases {
		r := req(tc.peer, tc.host, tc.minor)
		if got := srv.isDirectLocalLANRequest(r); got != tc.want {
			t.Errorf("%s: direct LAN request = %v, want %v", tc.name, got, tc.want)
		}
		if got := isDirectLocalLAN(r); got != tc.want {
			t.Errorf("%s: direct LAN = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPublicHostInsideLANAllowlistStaysDirect(t *testing.T) {
	t.Setenv("VIBARR_LAN_CIDRS", "100.64.0.0/10")
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "100.64.3.9:40000"
	r.Host = "100.64.3.2:9705"
	if !isDirectLocalLAN(r) {
		t.Fatal("a host address inside the configured home ranges must stay a direct request")
	}
}

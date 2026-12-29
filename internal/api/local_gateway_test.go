package api

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDirectLocalLANRefusesSubnetGateway(t *testing.T) {
	prev := localInterfaceAddrs
	t.Cleanup(func() { localInterfaceAddrs = prev })
	localInterfaceAddrs = func() ([]net.Addr, error) {
		_, n, _ := net.ParseCIDR("172.17.0.0/16")
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
			&net.IPNet{IP: net.ParseIP("172.17.0.2"), Mask: n.Mask},
		}, nil
	}
	cases := map[string]bool{
		"172.17.0.1:5000":   false, // bridge gateway: every published-port visitor looks like this
		"172.17.0.9:5000":   true,  // another device on the same subnet
		"172.17.0.2:5000":   true,  // this machine itself
		"192.168.1.20:5000": true,  // private peer outside our subnets
		"127.0.0.1:5000":    true,
		"203.0.113.5:5000":  false,
	}
	for addr, want := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = addr
		if got := isDirectLocalLAN(r); got != want {
			t.Errorf("isDirectLocalLAN(%s) = %v, want %v", addr, got, want)
		}
	}
}

// Kubernetes node ports and rootless Podman rewrite the visitor's address to a private one, so
// there a private address says nothing about who is calling.
func TestDirectLocalLANRefusesRewrittenSource(t *testing.T) {
	prevAddrs, prevContainer := localInterfaceAddrs, insideContainer
	t.Cleanup(func() { localInterfaceAddrs, insideContainer = prevAddrs, prevContainer })
	for _, tc := range []struct {
		name, own, peer, lan  string
		kubernetes, container bool
		want                  bool
	}{
		{name: "Kubernetes node", own: "10.244.1.7/24", peer: "10.240.0.5:5000", kubernetes: true, container: true},
		{name: "Kubernetes with the home range listed", own: "10.244.1.7/24", peer: "192.168.1.20:5000", lan: "192.168.1.0/24", kubernetes: true, container: true, want: true},
		{name: "rootless Podman", own: "10.0.2.100/24", peer: "10.0.2.100:5000", container: true},
		{name: "home device to a container", own: "172.17.0.2/16", peer: "192.168.1.20:5000", container: true, want: true},
		{name: "own address outside a container", own: "192.168.1.10/24", peer: "192.168.1.10:5000", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ip, n, err := net.ParseCIDR(tc.own)
			if err != nil {
				t.Fatal(err)
			}
			localInterfaceAddrs = func() ([]net.Addr, error) {
				return []net.Addr{&net.IPNet{IP: ip, Mask: n.Mask}}, nil
			}
			insideContainer = func() bool { return tc.container }
			host := ""
			if tc.kubernetes {
				host = "10.96.0.1"
			}
			t.Setenv("KUBERNETES_SERVICE_HOST", host)
			t.Setenv("VIBARR_LAN_CIDRS", tc.lan)
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tc.peer
			if got := isDirectLocalLAN(r); got != tc.want {
				t.Errorf("isDirectLocalLAN(%s) = %v, want %v", tc.peer, got, tc.want)
			}
		})
	}
}

func TestCloudflareGateOnKubernetesStillAnswersHealthProbes(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
	srv := newServerWithStoredCloudflare(t, CloudflareConfig{
		Setup: cfSetupProxied, PublicHost: cfPublicHost, TeamName: testAccessTeam, Audience: testAccessAudience, RequireAccessToken: true,
	})
	h := srv.Handler()
	for path, want := range map[string]int{
		"/ping":               http.StatusOK,
		"/api/v1/health":      http.StatusOK,
		"/api/v1/auth/status": http.StatusForbidden,
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "10.240.0.5:40000"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("GET %s from a node address = %d, want %d", path, rec.Code, want)
		}
	}
}

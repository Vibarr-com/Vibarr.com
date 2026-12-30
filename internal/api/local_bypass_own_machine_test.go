package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A forwarder on the same machine that adds no headers makes every internet visitor look like
// this machine, so its own addresses never count as somebody at home.
func TestLocalBypassRefusesThisMachinesOwnAddresses(t *testing.T) {
	prev := localInterfaceAddrs
	t.Cleanup(func() { localInterfaceAddrs = prev })
	localInterfaceAddrs = func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
			&net.IPNet{IP: net.ParseIP("192.168.1.10"), Mask: net.CIDRMask(24, 32)},
		}, nil
	}
	srv := newInternalTestServer(t)
	if _, err := srv.auth.CreateOwner(context.Background(), "owner", "OwnerPassword123!"); err != nil {
		t.Fatal(err)
	}
	srv.setAuthMode("local_bypass")
	h := srv.Handler()
	for peer, want := range map[string]int{
		"127.0.0.1:41234":           http.StatusUnauthorized,
		"[::1]:41234":               http.StatusUnauthorized,
		"[::ffff:127.0.0.1]:41234":  http.StatusUnauthorized,
		"192.168.1.10:41234":        http.StatusUnauthorized,
		"192.168.1.20:41234":        http.StatusOK,
		"[::ffff:192.168.1.20]:999": http.StatusOK,
	} {
		req := httptest.NewRequest(http.MethodGet, "http://localhost:9705/api/v1/auth/me", nil)
		req.RemoteAddr = peer
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("home-network sign-in from %s = %d, want %d", peer, rec.Code, want)
		}
	}
}

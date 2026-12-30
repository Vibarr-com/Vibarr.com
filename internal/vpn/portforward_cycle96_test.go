package vpn_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/vpn"
)

func TestProbeGluetunSurfacesPortForwardAuthDetail(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/vpn/status":
			_, _ = w.Write([]byte(`{"status":"running"}`))
		case "/v1/publicip/ip":
			_, _ = w.Write([]byte(`{"public_ip":"185.159.157.99","country":"Switzerland"}`))
		case "/v1/portforward":
			// Gluetun auth/config.toml allows status/publicip but omits /v1/portforward -> HTTP 401
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mock.Close()

	st, err := vpn.ProbeGluetun(context.Background(), mock.URL, vpn.ControlAuth{Mode: "apikey", Secret: "k"}, nil)
	if err != nil {
		t.Fatalf("ProbeGluetun should succeed when tunnel is up even if /v1/portforward is 401: %v", err)
	}
	if !st.Connected || st.PublicIP != "185.159.157.99" {
		t.Fatalf("expected connected tunnel status, got %+v", st)
	}
	if !strings.Contains(st.PortForwardDetail, "/v1/portforward") {
		t.Fatalf("expected actionable PortForwardDetail hint on 401, got %q", st.PortForwardDetail)
	}
}

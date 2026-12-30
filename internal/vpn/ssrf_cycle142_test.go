package vpn

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVPNProbeDialSSRFBlocksMetadataAllowsSelfHostedGluetun(t *testing.T) {
	for _, bad := range []string{
		"169.254.169.254:8000",
		"[::ffff:169.254.169.254]:8000",
		"[fd00:ec2::254]:80",
		"[64:ff9b::169.254.169.254]:80",
		"[fe80::1]:8000",
		"0.0.0.0:8000",
		"[::]:8000",
	} {
		if err := checkVPNDialAddress(bad); err == nil {
			t.Errorf("expected checkVPNDialAddress(%q) to block", bad)
		}
	}
	for _, ok := range []string{
		"127.0.0.1:18000",
		"[::1]:8000",
		"10.255.0.1:8000",
		"172.18.0.2:8000",
		"192.168.1.50:8000",
		"100.64.0.2:8000",
	} {
		if err := checkVPNDialAddress(ok); err != nil {
			t.Errorf("expected checkVPNDialAddress(%q) to allow LAN/loopback, got %v", ok, err)
		}
	}

	hc := newHardenedProbeClient()
	_, _, err := doGluetunGET(context.Background(), hc, "http://169.254.169.254/v1/publicip/ip", ControlAuth{})
	if err == nil || !strings.Contains(err.Error(), "dial blocked") {
		t.Fatalf("expected metadata Gluetun probe blocked at dial time, got %v", err)
	}

	// Local Gluetun mock still succeeds.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"public_ip":"198.51.100.7"}`))
	}))
	defer srv.Close()

	code, body, err := doGluetunGET(context.Background(), hc, srv.URL+"/v1/publicip/ip", ControlAuth{})
	if err != nil || code != http.StatusOK || !strings.Contains(string(body), "198.51.100.7") {
		t.Fatalf("expected loopback Gluetun probe OK, got code=%d body=%q err=%v", code, string(body), err)
	}
}

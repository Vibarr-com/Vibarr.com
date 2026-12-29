package vpn_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/vpn"
)

func TestProbeDoesNotTreatNonIPAnswerAsProofOfTunnel(t *testing.T) {
	garbage := `<img src=x onerror=alert(1)>` + strings.Repeat("A", 4000)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/publicip/ip" {
			_, _ = w.Write([]byte(`{"public_ip":"` + garbage + `","country":"` + strings.Repeat("C", 4000) + `"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	st, err := vpn.ProbeGluetun(context.Background(), mock.URL, vpn.ControlAuth{}, nil)
	if err != nil {
		t.Fatalf("ProbeGluetun: %v", err)
	}
	if st.Connected {
		t.Fatalf("a public_ip value that is not an IP address must not count as a connected tunnel: %+v", st)
	}
	if st.PublicIP != "" {
		t.Fatalf("non-IP public_ip must be discarded, got %d bytes", len(st.PublicIP))
	}
	if len(st.Country) > 64 {
		t.Fatalf("country label must be bounded, got %d bytes", len(st.Country))
	}
}

func TestProbeAcceptsIPv4AndIPv6PublicAddresses(t *testing.T) {
	for _, ip := range []string{"185.159.157.42", "2a02:6ea0:c501::10"} {
		mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/publicip/ip" {
				_, _ = w.Write([]byte(`{"public_ip":" ` + ip + ` ","country":"Switzerland"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		st, err := vpn.ProbeGluetun(context.Background(), mock.URL, vpn.ControlAuth{}, nil)
		mock.Close()
		if err != nil {
			t.Fatalf("ProbeGluetun(%s): %v", ip, err)
		}
		if !st.Connected || st.PublicIP != ip || st.Country != "Switzerland" {
			t.Fatalf("expected connected tunnel with public IP %s, got %+v", ip, st)
		}
	}
}

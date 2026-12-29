package vpn_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/vpn"
)

func TestQuickRegionsAreNamesGluetunKnows(t *testing.T) {
	// Spellings from Gluetun's own server list where they differ from plain country names.
	own := map[string][]string{
		"pia":     {"Netherlands", "Switzerland", "SE Stockholm", "DE Berlin", "DE Frankfurt", "CA Toronto", "UK London"},
		"mullvad": {"Switzerland", "Netherlands", "Sweden", "Germany", "Canada", "USA", "UK"},
	}
	countries := []string{"Switzerland", "Netherlands", "Sweden", "Germany", "Canada", "United States", "United Kingdom"}
	for _, p := range vpn.BuiltinPresets() {
		if p.RegionVar == "" {
			continue
		}
		known := own[p.ID]
		if known == nil {
			known = countries
		}
		if !slices.Contains(p.QuickRegions, p.DefaultRegion) {
			t.Errorf("%s: the default %q must be one of the buttons %q", p.ID, p.DefaultRegion, p.QuickRegions)
		}
		for _, name := range p.QuickRegions {
			if !slices.Contains(known, name) {
				t.Errorf("%s: Gluetun does not know %q", p.ID, name)
			}
		}
	}
}

func TestGluetunControlProbeLegacyAndV3(t *testing.T) {
	// Legacy routes (/v1/publicip/ip + /v1/openvpn/portforwarded, no auth)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/publicip/ip":
			_, _ = w.Write([]byte(`{"public_ip":"185.159.157.42","country":"Switzerland"}`))
		case "/v1/openvpn/portforwarded":
			_, _ = w.Write([]byte(`{"port":51413}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mock.Close()

	st, err := vpn.ProbeGluetun(context.Background(), mock.URL, vpn.ControlAuth{}, nil)
	if err != nil {
		t.Fatalf("ProbeGluetun: %v", err)
	}
	if !st.Connected || st.PublicIP != "185.159.157.42" || st.ForwardedPort != 51413 {
		t.Fatalf("unexpected Gluetun status: %+v", st)
	}
}

func TestGluetunControlProbeAPIKeyAndV3Routes(t *testing.T) {
	const wantKey = "super-secret-gluetun-token"
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != wantKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/vpn/status":
			_, _ = w.Write([]byte(`{"status":"running"}`))
		case "/v1/publicip/ip":
			_, _ = w.Write([]byte(`{"public_ip":"","country":""}`)) // PUBLICIP_ENABLED=off
		case "/v1/portforward":
			_, _ = w.Write([]byte(`{"port":44321}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mock.Close()

	// Missing key -> ErrAuthFailed (and never leaks secret)
	if _, err := vpn.ProbeGluetun(context.Background(), mock.URL, vpn.ControlAuth{Mode: "apikey", Secret: "wrong-key-xyz"}, nil); !errors.Is(err, vpn.ErrAuthFailed) {
		t.Fatalf("expected ErrAuthFailed on bad key, got %v", err)
	} else if strings.Contains(err.Error(), "wrong-key-xyz") {
		t.Fatalf("error message leaked secret: %v", err)
	}

	// Valid key -> connected even with PUBLICIP_ENABLED=off + v3 /v1/portforward
	st, err := vpn.ProbeGluetun(context.Background(), mock.URL, vpn.ControlAuth{Mode: "apikey", Secret: wantKey}, nil)
	if err != nil {
		t.Fatalf("expected success with valid X-API-Key, got %v", err)
	}
	if !st.Connected || st.VPNStatus != "running" || st.ForwardedPort != 44321 {
		t.Fatalf("unexpected v3 status: %+v", st)
	}
}

func TestGluetunControlProbeBasicAuth(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "vibarr" || p != "secret-pass" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/vpn/status":
			_, _ = w.Write([]byte(`{"status":"running"}`))
		case "/v1/publicip/ip":
			_, _ = w.Write([]byte(`{"public_ip":"91.200.12.5","country":"Netherlands"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mock.Close()

	st, err := vpn.ProbeGluetun(context.Background(), mock.URL, vpn.ControlAuth{
		Mode:     "basic",
		Username: "vibarr",
		Secret:   "secret-pass",
	}, nil)
	if err != nil {
		t.Fatalf("basic auth probe failed: %v", err)
	}
	if !st.Connected || st.PublicIP != "91.200.12.5" || st.Country != "Netherlands" {
		t.Fatalf("unexpected basic auth status: %+v", st)
	}
}

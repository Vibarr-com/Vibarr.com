package vpn_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/vpn"
)

func TestCheckTorrentBlocksUnexpectedHTTPWhenFailOpen(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/vpn/status", "/v1/openvpn/status":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	g := vpn.NewGuard(dbm, nil, nil)
	killOn := true
	failClosed := false
	url := srv.URL
	if _, err := g.UpdateConfig(context.Background(), vpn.ConfigPatch{
		KillSwitchEnabled:      &killOn,
		FailClosedOnProbeError: &failClosed,
		GluetunControlURL:      &url,
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	if err := g.CheckTorrent(context.Background(), "test", "release"); err == nil {
		t.Fatalf("expected CheckTorrent to block on HTTP 500 even with fail_closed_on_probe_error=false")
	}
	if cfg := g.GetConfig(context.Background()); cfg.LastStatus != "unknown" {
		t.Fatalf("expected LastStatus=unknown, got %q", cfg.LastStatus)
	}
}

func TestWireGuardWarnsOnIPv6OnlyFullTunnel(t *testing.T) {
	sample, err := vpn.GenerateSampleWireGuard("mullvad")
	if err != nil {
		t.Fatalf("GenerateSampleWireGuard: %v", err)
	}
	// Replace AllowedIPs = 0.0.0.0/0, ::/0 with IPv6-only ::/0.
	conf := ""
	for _, line := range splitLines(sample) {
		if len(line) >= 10 && line[:10] == "AllowedIPs" {
			conf += "AllowedIPs = ::/0\n"
		} else {
			conf += line + "\n"
		}
	}
	rep := vpn.ParseAndValidateWireGuard(conf)
	found := false
	for _, f := range rep.Findings {
		if f.Code == "ipv4_leak" && f.Severity == "warning" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected ipv4_leak warning for ::/0-only AllowedIPs, got findings=%+v", rep.Findings)
	}
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func TestGenerateComposeRejectsColonInCountry(t *testing.T) {
	if _, err := vpn.GenerateCompose(vpn.ComposeRequest{
		Provider:        "protonvpn",
		VPNType:         "wireguard",
		ServerCountries: "Foo: Bar",
	}); err == nil {
		t.Fatalf("expected GenerateCompose to reject colon in ServerCountries")
	}
}

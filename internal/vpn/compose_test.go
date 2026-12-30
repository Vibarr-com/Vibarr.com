package vpn_test

import (
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/vpn"
)

func TestGenerateComposeAllProvidersAndProtocols(t *testing.T) {
	for _, preset := range vpn.BuiltinPresets() {
		for _, proto := range preset.Protocols {
			res, err := vpn.GenerateCompose(vpn.ComposeRequest{
				Provider:            preset.ID,
				VPNType:             proto,
				ServerCountries:     "Switzerland",
				ServerRegions:       "Netherlands",
				PortForwarding:      true,
				StaticForwardedPort: 51413,
				Clients:             []string{"qbittorrent", "transmission"},
				ControlAuth:         "apikey",
				ControlPort:         8000,
			})
			if err != nil {
				t.Fatalf("GenerateCompose(%s, %s) failed: %v", preset.ID, proto, err)
			}
			if !strings.Contains(res.ComposeYAML, "VPN_SERVICE_PROVIDER="+preset.GluetunName) {
				t.Fatalf("%s/%s compose missing provider name", preset.ID, proto)
			}
			if !strings.Contains(res.ComposeYAML, "VPN_TYPE="+proto) {
				t.Fatalf("%s/%s compose missing VPN_TYPE", preset.ID, proto)
			}
			if !strings.Contains(res.ComposeYAML, `network_mode: "service:gluetun"`) {
				t.Fatalf("%s/%s compose missing service:gluetun network_mode", preset.ID, proto)
			}
			if !strings.Contains(res.EnvExample, "GLUETUN_API_KEY=") {
				t.Fatalf("%s/%s env_example missing GLUETUN_API_KEY", preset.ID, proto)
			}
			if preset.PortForward == "auto" && !strings.Contains(res.ComposeYAML, "VPN_PORT_FORWARDING=on") {
				t.Fatalf("%s should include VPN_PORT_FORWARDING=on", preset.ID)
			}
			if preset.PortForward == "static" && !strings.Contains(res.ComposeYAML, "FIREWALL_VPN_INPUT_PORTS=51413") {
				t.Fatalf("%s should include FIREWALL_VPN_INPUT_PORTS=51413", preset.ID)
			}
			if preset.PortForward == "none" && len(res.Warnings) == 0 {
				t.Fatalf("%s should warn when port forwarding requested", preset.ID)
			}
		}
	}
}

func TestGenerateComposeRejectsBadInputs(t *testing.T) {
	if _, err := vpn.GenerateCompose(vpn.ComposeRequest{Provider: "pia", VPNType: "wireguard"}); err == nil {
		t.Fatalf("expected PIA + wireguard rejection")
	}
	if _, err := vpn.GenerateCompose(vpn.ComposeRequest{Provider: "protonvpn", ServerCountries: "CH\n  evil: true"}); err == nil {
		t.Fatalf("expected newline injection rejection")
	}
	if _, err := vpn.GenerateCompose(vpn.ComposeRequest{Provider: "protonvpn", ServerCountries: "${SECRET}"}); err == nil {
		t.Fatalf("expected env interpolation rejection")
	}
}

func TestGenerateSampleWireGuardPassesValidator(t *testing.T) {
	conf, err := vpn.GenerateSampleWireGuard("protonvpn")
	if err != nil {
		t.Fatalf("GenerateSampleWireGuard: %v", err)
	}
	rep := vpn.ParseAndValidateWireGuard(conf)
	if !rep.Valid {
		t.Fatalf("sample WireGuard config failed validation: %+v", rep.Findings)
	}
	if rep.InterfacePublicKeyFP == "" || len(rep.Peers) != 1 || !rep.Peers[0].FullV4 || !rep.Peers[0].FullV6 {
		t.Fatalf("unexpected sample validation summary: %+v", rep)
	}
}

func TestGenerateComposeRunsVibarrInsideGluetunByDefault(t *testing.T) {
	res, err := vpn.GenerateCompose(vpn.ComposeRequest{Provider: "protonvpn"})
	if err != nil {
		t.Fatal(err)
	}
	yaml := res.ComposeYAML
	vibarr := strings.Index(yaml, "\n  vibarr:\n")
	if vibarr < 0 {
		t.Fatalf("compose has no vibarr service:\n%s", yaml)
	}
	block := yaml[vibarr+1:]
	if end := strings.Index(block, "\n\n"); end > 0 {
		block = block[:end]
	}
	if !strings.Contains(block, `network_mode: "service:gluetun"`) {
		t.Fatalf("vibarr must share Gluetun's network:\n%s", block)
	}
	if !strings.Contains(yaml, `"9705:9705"`) {
		t.Fatalf("the Vibarr web port must be published on the gluetun service:\n%s", yaml)
	}
	if strings.Contains(yaml, "qbittorrent:") || strings.Contains(yaml, "transmission:") {
		t.Fatalf("no external torrent client was asked for:\n%s", yaml)
	}
	if got := res.Hints["gluetun_control_url"]; got != "http://127.0.0.1:8000" {
		t.Fatalf("inside Gluetun's network the control URL is its own port, got %q", got)
	}
}

func TestGenerateComposeAirVPNOpenVPNAsksForCertificateAndKey(t *testing.T) {
	res, err := vpn.GenerateCompose(vpn.ComposeRequest{Provider: "airvpn", VPNType: "openvpn"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"OPENVPN_CERT", "OPENVPN_KEY"} {
		if !strings.Contains(res.ComposeYAML, name+"=${"+name+"}") || !strings.Contains(res.EnvExample, name+"=") {
			t.Errorf("%s is missing from the stack or its env file", name)
		}
	}
	if strings.Contains(res.ComposeYAML+res.EnvExample, "OPENVPN_USER") {
		t.Error("AirVPN has no OpenVPN user name to ask for")
	}
	if !strings.Contains(strings.Join(res.Warnings, " "), "certificate") {
		t.Errorf("the owner must be told where the certificate comes from, got %q", res.Warnings)
	}
}

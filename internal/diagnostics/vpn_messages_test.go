package diagnostics

import (
	"strings"
	"testing"
)

func TestTorrentVPNGuardSaysWhyTorrentsArePausedAndWhatToCheck(t *testing.T) {
	for _, status := range []string{"", "disconnected"} {
		c := checkTorrentVPNGuard(true, true, false, status)
		if c.Status != "error" || c.Action != "open_vpn" {
			t.Fatalf("kill-switch on, VPN down (%q) = %+v, want error + open_vpn", status, c)
		}
		for _, w := range []string{"torrents are paused", "VPN settings", "running"} {
			if !strings.Contains(c.Detail, w) {
				t.Errorf("status %q: detail %q lacks %q", status, c.Detail, w)
			}
		}
		if strings.Contains(c.Detail, "tunnel") || strings.Contains(c.Detail, "unhealthy") {
			t.Errorf("status %q: detail uses jargon: %s", status, c.Detail)
		}
	}
}

func TestTorrentVPNGuardNamesTheCauseWithoutTheStatusCode(t *testing.T) {
	cases := []struct{ status, cause, next string }{
		{"auth_failed", "refused Vibarr's login", "API key"},
		{"unreachable", "cannot reach the VPN container", "address is correct"},
		{"unconfigured", "no VPN container address is set", "enter the address"},
		{"disconnected", "the VPN is disconnected", "running and connected"},
		{"something_new", "the VPN is disconnected", "running and connected"},
	}
	for _, tc := range cases {
		c := checkTorrentVPNGuard(true, true, false, tc.status)
		if c.Status != "error" || c.Action != "open_vpn" {
			t.Fatalf("status %q = %+v, want error + open_vpn", tc.status, c)
		}
		for _, w := range []string{tc.cause, tc.next, "torrents are paused", "VPN settings"} {
			if !strings.Contains(c.Detail, w) {
				t.Errorf("status %q: detail %q lacks %q", tc.status, c.Detail, w)
			}
		}
		if strings.Contains(c.Detail, "_") {
			t.Errorf("status %q: detail shows a status code: %s", tc.status, c.Detail)
		}
	}
}

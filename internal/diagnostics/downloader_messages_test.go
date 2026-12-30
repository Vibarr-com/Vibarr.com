package diagnostics

import (
	"strings"
	"testing"
)

func TestDownloaderReadinessNamesTheProtocolThatIsNotReady(t *testing.T) {
	cases := []struct {
		name            string
		usenet, torrent bool
		readyU, readyT  int
		status          string
		want            []string
	}{
		{"nothing turned on", false, false, 0, 0, "warn", []string{"Neither Usenet nor torrents is turned on"}},
		{"usenet on, no provider", true, false, 0, 0, "warn", []string{"no Usenet provider", "server address"}},
		{"torrents on, client off", false, true, 0, 0, "warn", []string{"torrent client is turned off"}},
		{"both on, none ready", true, true, 0, 0, "warn", []string{"no Usenet provider", "torrent client is turned off"}},
		{"both on, usenet missing", true, true, 0, 1, "ok", []string{"1 ready", "Usenet is turned on but has no enabled provider"}},
		{"both on, torrent client off", true, true, 2, 0, "ok", []string{"2 ready", "torrent client is turned off"}},
		{"both ready", true, true, 1, 1, "ok", []string{"2 ready"}},
	}
	for _, c := range cases {
		got := checkDownloaderReadiness("both", "vibarr", c.usenet, c.torrent, c.readyU, c.readyT)
		if got.Status != c.status {
			t.Errorf("%s: status %q, want %q (%s)", c.name, got.Status, c.status, got.Detail)
		}
		if c.status == "warn" && got.Action != "open_clients" {
			t.Errorf("%s: action %q, want open_clients", c.name, got.Action)
		}
		for _, w := range c.want {
			if !strings.Contains(got.Detail, w) {
				t.Errorf("%s: detail %q lacks %q", c.name, got.Detail, w)
			}
		}
	}
	if got := checkDownloaderReadiness("both", "vibarr", true, true, 1, 1); strings.Contains(got.Detail, "turned") {
		t.Errorf("all ready: detail should not mention a problem: %s", got.Detail)
	}
}

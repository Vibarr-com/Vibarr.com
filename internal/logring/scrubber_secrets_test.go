package logring

import (
	"strings"
	"testing"
)

func TestScrubStringRedactsTrackerAndIndexerSecrets(t *testing.T) {
	samples := []struct {
		in     string
		secret string
	}{
		{"https://tracker.example/announce?passkey=PK99887766&info_hash=abc", "PK99887766"},
		{"https://tracker.example/rss?rsskey=RSSSECRET123&authkey=AUTHSECRET456", "RSSSECRET123"},
		{"https://tracker.example/rss?rsskey=RSSSECRET123&authkey=AUTHSECRET456", "AUTHSECRET456"},
		{"https://tracker.example/dl?torrent_pass=TPASS7890&pwd=MYPASSWORD", "TPASS7890"},
		{"https://tracker.example/dl?torrent_pass=TPASS7890&pwd=MYPASSWORD", "MYPASSWORD"},
		{"https://nzb.example/rss?t=2000&r=NEWZNABRSSKEY99&num=50", "NEWZNABRSSKEY99"},
	}
	for _, tc := range samples {
		out := ScrubString(tc.in)
		if strings.Contains(out, tc.secret) {
			t.Errorf("ScrubString(%q) leaked %q -> %q", tc.in, tc.secret, out)
		}
	}
	for _, k := range []string{"passkey", "rsskey", "authkey", "torrent_pass"} {
		if got := ScrubAttr(k, "super-secret-value"); got != "[redacted]" {
			t.Errorf("ScrubAttr(%q) = %v, want [redacted]", k, got)
		}
	}
}

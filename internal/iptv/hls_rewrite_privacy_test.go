package iptv

import (
	"net/url"
	"strings"
	"testing"
)

// A rewritten playlist must not carry the upstream's name anywhere: not in comments, free-text titles,
// session data, ad markers or key URIs with schemes the proxy does not relay.
func TestRewriteHLSLeavesNoTraceOfUpstream(t *testing.T) {
	svc, _ := newTestService(t)
	base, _ := url.Parse("https://alice:s3cret@up.example:8443/live/index.m3u8?token=tok123")
	in := "#EXTM3U\n" +
		"# origin up.example user alice\n" +
		"#EXT-X-SESSION-DATA:DATA-ID=\"com.example.host\",VALUE=\"UP.EXAMPLE\"\n" +
		"#EXT-X-DATERANGE:ID=\"ad\",START-DATE=\"2026-01-01T00:00:00Z\",X-AD-URL=\"https://ads.example/beacon?u=alice\"\n" +
		"#EXT-X-KEY:METHOD=AES-128,URI=\"rtmp://keys.example/k\",IV=0x01\n" +
		"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://key-id-7\"\n" +
		"#EXT-X-MAP:URI=\"init.mp4\"\n" +
		"#EXTINF:6.0,Now playing on https://up.example\n" +
		"seg1.ts\n" +
		"#EXTINF:6.0,Plain title\n" +
		"https://alice:s3cret@up.example:8443/live/seg2.ts?token=tok123\n" +
		"#EXT-X-ENDLIST\n"
	out := string(svc.rewriteHLS([]byte(in), base, 7))
	for _, bad := range []string{"up.example", "UP.EXAMPLE", "alice", "s3cret", "tok123", "ads.example", "keys.example", "rtmp", "origin"} {
		if strings.Contains(out, bad) {
			t.Errorf("rewritten playlist still contains %q:\n%s", bad, out)
		}
	}
	for _, keep := range []string{"#EXTM3U", `URI="skd://key-id-7"`, `#EXT-X-MAP:URI="7?seg=`, "#EXTINF:6.0,\n7?seg=", "#EXTINF:6.0,Plain title\n7?seg=", "#EXT-X-ENDLIST"} {
		if !strings.Contains(out, keep) {
			t.Errorf("rewritten playlist lost %q:\n%s", keep, out)
		}
	}
}

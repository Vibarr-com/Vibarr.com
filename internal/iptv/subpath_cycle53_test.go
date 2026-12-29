package iptv

import (
	"net/url"
	"strings"
	"testing"
)

// Every rewritten URI must be relative ("{id}?seg=...") so it resolves against whatever path the
// playlist was served from, including a reverse-proxy Base URL like /vibarr. A root-anchored
// "/api/v1/player/iptv/..." would 404 behind a subpath.
func TestRewriteHLSURIsAreSubpathRelative(t *testing.T) {
	svc, _ := newTestService(t)
	base, _ := url.Parse("http://up.example/live/chan/index.m3u8")
	in := "#EXTM3U\n" +
		"#EXT-X-MAP:URI=\"init.mp4\"\n" +
		"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",URI=\"audio/en.m3u8\"\n" +
		"#EXT-X-I-FRAME-STREAM-INF:BANDWIDTH=1,URI=\"iframes.m3u8\"\n" +
		"#EXT-X-KEY:METHOD=AES-128,URI=\"https://keys.example/k\"\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=1\n/abs/hi.m3u8\n" +
		"#EXTINF:6,\nseg.ts\n"
	out := string(svc.rewriteHLS([]byte(in), base, 42))

	served, _ := url.Parse("https://media.example/vibarr/api/v1/player/iptv/stream/42")
	count := 0
	check := func(ref string) {
		count++
		if !strings.HasPrefix(ref, "42?seg=") {
			t.Fatalf("URI not channel-relative: %q\n%s", ref, out)
		}
		u, err := served.Parse(ref)
		if err != nil || u.Path != "/vibarr/api/v1/player/iptv/stream/42" || u.Query().Get("seg") == "" {
			t.Fatalf("URI %q resolves to %v (err %v), want the subpath stream route", ref, u, err)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case !strings.HasPrefix(line, "#"):
			check(line)
		case strings.Contains(line, `URI="`):
			rest := line[strings.Index(line, `URI="`)+5:]
			check(rest[:strings.IndexByte(rest, '"')])
		}
	}
	if count != 6 {
		t.Fatalf("expected 6 rewritten URIs, saw %d:\n%s", count, out)
	}
	for _, leak := range []string{"up.example", "keys.example", "/api/", "/abs/"} {
		if strings.Contains(out, leak) {
			t.Fatalf("rewritten playlist leaks %q:\n%s", leak, out)
		}
	}
}

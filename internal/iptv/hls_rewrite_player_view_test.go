package iptv

import (
	"net/url"
	"strings"
	"testing"
)

// playerAddresses lists every address a lenient player opens for a playlist: lines end at LF, CR or
// NUL, attribute values may be unquoted or unterminated, and a backslash escapes inside quotes.
func playerAddresses(playlist string) []string {
	var out []string
	for _, line := range strings.FieldsFunc(playlist, func(r rune) bool { return r == '\n' || r == '\r' || r == 0 }) {
		if !strings.HasPrefix(line, "#") {
			out = append(out, line)
			continue
		}
		_, rest, ok := strings.Cut(line, ":")
		if !ok || strings.HasPrefix(line, "#EXTINF") {
			continue
		}
		for {
			rest = strings.TrimLeft(rest, " \t\v\f,")
			name, after, found := strings.Cut(rest, "=")
			if !found {
				break
			}
			var val strings.Builder
			i := 0
			if strings.HasPrefix(after, `"`) {
				for i = 1; i < len(after) && after[i] != '"'; i++ {
					if after[i] == '\\' && i+1 < len(after) {
						i++
					}
					val.WriteByte(after[i])
				}
				i = min(i+1, len(after))
			} else {
				for ; i < len(after) && !strings.ContainsRune(" \t\v\f,", rune(after[i])); i++ {
					val.WriteByte(after[i])
				}
			}
			if name == "URI" {
				out = append(out, val.String())
			}
			rest = after[i:]
		}
	}
	return out
}

func TestRewriteHLSMapsEveryAddressAPlayerWouldOpen(t *testing.T) {
	svc, _ := newTestService(t)
	base, _ := url.Parse("http://tuner.example/live/index.m3u8")
	mapURL := func(_ *url.URL, sealed string) string { return "/relay/item.ts?t=" + sealed }
	const inner = "//inner.example:8080/path.ts?x=1"
	cases := map[string]struct {
		line string
		want int // addresses left for the player, the closing segment included
	}{
		"unquoted key":            {"#EXT-X-KEY:METHOD=AES-128,URI=" + inner + ",IV=0x01", 2},
		"unquoted map":            {"#EXT-X-MAP:URI=" + inner, 2},
		"unquoted media":          {`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="a",NAME="English, US",URI=` + inner, 2},
		"space before the value":  {"#EXT-X-MAP:URI= " + inner, 2},
		"space instead of comma":  {"#EXT-X-KEY:METHOD=AES-128 URI=" + inner, 1},
		"unterminated quote":      {`#EXT-X-MAP:URI="` + inner, 1},
		"escaped quote":           {`#EXT-X-MEDIA:NAME="a\",X=",URI=` + inner + `,Y="b"`, 1},
		"quote ends after escape": {`#EXT-X-MEDIA:NAME="a\",URI="en.m3u8",X=",URI=` + inner + `,Y="`, 2},
		"return in a title":       {"#EXTINF:4.0,\r" + inner, 2},
		"NUL in a title":          {"#EXTINF:4.0,\x00" + inner, 2},
		"return in a tag":         {"#EXT-X-VERSION:3\r" + inner, 2},
		"return before a key":     {"#EXT-X-VERSION:3\r#EXT-X-KEY:METHOD=AES-128,URI=" + inner, 2},
		"unsupported scheme":      {"#EXT-X-MAP:URI=file:///etc/hosts", 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			in := "#EXTM3U\n" + tc.line + "\n#EXTINF:4.0,\nseg1.ts\n"
			out := string(svc.rewriteHLSWithMapper([]byte(in), base, 7, base.String(), mapURL))
			got := playerAddresses(out)
			for _, addr := range got {
				if !strings.HasPrefix(addr, "/relay/item.ts?t=") {
					t.Errorf("player would open %q directly:\n%q", addr, out)
				}
			}
			if len(got) != tc.want {
				t.Errorf("got %d addresses, want %d:\n%q", len(got), tc.want, out)
			}
		})
	}
}

// Tidying the tags must not lose what a normal playlist says.
func TestRewriteHLSKeepsOtherTagDetails(t *testing.T) {
	svc, _ := newTestService(t)
	base, _ := url.Parse("http://tuner.example/live/index.m3u8")
	mapURL := func(u *url.URL, _ string) string { return "/relay" + u.Path }
	in := "#EXTM3U\r\n" +
		"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",NAME=\"English, US\",DEFAULT=YES,URI=\"en.m3u8\"\r\n" +
		"#EXT-X-KEY:METHOD=AES-128, URI=key.bin,IV=0x01\r\n" +
		"#EXT-X-MAP:URI=\"init.mp4\",BYTERANGE=\"100@0\"\r\n" +
		"#EXTINF:6.0,Security news\r\n" +
		"seg1.ts\r\n"
	want := "#EXTM3U\n" +
		"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",NAME=\"English, US\",DEFAULT=YES,URI=\"/relay/live/en.m3u8\"\n" +
		"#EXT-X-KEY:METHOD=AES-128,URI=\"/relay/live/key.bin\",IV=0x01\n" +
		"#EXT-X-MAP:URI=\"/relay/live/init.mp4\",BYTERANGE=\"100@0\"\n" +
		"#EXTINF:6.0,Security news\n" +
		"/relay/live/seg1.ts\n"
	if got := string(svc.rewriteHLSWithMapper([]byte(in), base, 7, base.String(), mapURL)); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

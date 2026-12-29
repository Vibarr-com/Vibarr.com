package downloads

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCycle160CleanTitleUTF8ByteCapForStagingFolders(t *testing.T) {
	// 150 CJK runes = 450 UTF-8 bytes -> would crash os.MkdirAll with ENAMETOOLONG.
	raw := strings.Repeat("鬼滅の刃無限列車編", 20)
	got := cleanTitle(raw)
	if !utf8.ValidString(got) {
		t.Fatalf("cleanTitle returned invalid UTF-8: %q", got)
	}
	if len(got) > maxCleanTitleBytes {
		t.Fatalf("cleanTitle byte length = %d, want <= %d", len(got), maxCleanTitleBytes)
	}
	// Combined with "-abcdef" suffix from native_usenet.go, stays well below 255-byte NAME_MAX.
	if len(got+"-abcdef") > 200 {
		t.Fatalf("folder name length %d too close to NAME_MAX", len(got+"-abcdef"))
	}
	// BiDi spoofing + trailing dot stripped cleanly.
	bidi := "Show\u202eName..."
	gotBidi := cleanTitle(bidi)
	if strings.ContainsRune(gotBidi, '\u202e') || strings.HasSuffix(gotBidi, ".") {
		t.Fatalf("cleanTitle did not strip BiDi/trailing dots: %q", gotBidi)
	}
}

func TestCycle160RedactStringJSONEscapedAndEncodedSecrets(t *testing.T) {
	// JSON-escaped \u0026 before apikey= previously bypassed \b word boundary!
	cases := []struct {
		name   string
		in     string
		secret string
		forbid string
	}{
		{
			name:   "JSON escaped u0026 relative query",
			in:     `{"error":"HTTP 429 on /1/api?t=caps\u0026apikey=PROWLARR_SECRET_999\u0026cat=2000"}`,
			forbid: "PROWLARR_SECRET_999",
		},
		{
			name:   "URL encoded %26 and %3D",
			in:     `upstream proxy failed: /api%3Ft%3Dsearch%26apikey%3DENCODED_SECRET_777%26q%3Ddune`,
			forbid: "ENCODED_SECRET_777",
		},
		{
			name:   "Explicit secret with ampersand JSON escaped",
			in:     `body echoed secret part my\u0026key123 in error`,
			secret: "my&key123",
			forbid: `my\u0026key123`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out string
			if tc.secret != "" {
				out = RedactString(tc.in, tc.secret)
			} else {
				out = RedactString(tc.in)
			}
			if strings.Contains(out, tc.forbid) {
				t.Fatalf("secret %q leaked in %q", tc.forbid, out)
			}
		})
	}

	// Long multi-byte UTF-8 error message truncation must stay valid UTF-8.
	longUTF8 := strings.Repeat("エラー発生テスト", 40)
	trunc := RedactString(longUTF8)
	if !utf8.ValidString(trunc) {
		t.Fatalf("truncated RedactString produced invalid UTF-8: %q", trunc)
	}
}

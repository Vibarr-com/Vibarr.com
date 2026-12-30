package api

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitizeM3UTitleKeepsOnePlainLine(t *testing.T) {
	for _, sep := range []string{"\r", "\n", "\v", "\f", "\u0085", "\u2028", "\u2029", "\x00", "\x1b"} {
		got := sanitizeM3UTitle("Movie"+sep+"#EXTINF:-1,Other"+sep+"http://evil.example/x.mp4", "")
		if strings.ContainsAny(got, "\r\n\v\f\u0085\u2028\u2029\x00\x1b") {
			t.Fatalf("title with separator %q still breaks the playlist line: %q", sep, got)
		}
	}

	long := strings.Repeat("映", 100)
	got := sanitizeM3UTitle(long, "")
	if !utf8.ValidString(got) {
		t.Fatalf("long title was cut in the middle of a character: %q", got)
	}
	if len(got) > 200 {
		t.Fatalf("long title = %d bytes, want at most 200", len(got))
	}

	if got := sanitizeM3UTitle("\x00\x01", ""); got != "Vibarr Stream" {
		t.Fatalf("title of only control characters = %q, want the default name", got)
	}
}

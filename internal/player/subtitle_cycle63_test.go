package player_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/player"
)

func TestDecodeSubtitleTextCharsets(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
		want string
	}{
		{"utf8 bom", append([]byte{0xEF, 0xBB, 0xBF}, []byte("Café")...), "Café"},
		{"plain utf8", []byte("Grüße"), "Grüße"},
		{"latin1", []byte{'C', 'a', 'f', 0xE9, ' ', 0xE0, ' ', 0xF1}, "Café à ñ"},
		{"cp1252 smart quotes", []byte{0x93, 'h', 'i', 0x94, ' ', 0x80, ' ', 0x85}, "\u201chi\u201d \u20ac \u2026"},
		{"utf16le bom", []byte{0xFF, 0xFE, 'H', 0, 0xE9, 0}, "Hé"},
		{"utf16be bom", []byte{0xFE, 0xFF, 0, 'H', 0, 0xE9}, "Hé"},
	}
	for _, tc := range cases {
		got := player.DecodeSubtitleText(tc.raw)
		if got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("%s: output is not valid UTF-8", tc.name)
		}
	}
}

func TestRenderVTTEdgeCases(t *testing.T) {
	srt := "\ufeff1\r\n0:00:01,5 --> 1:02:03,250\r\n{\\an8}<i>Line one\r\nline two</i>\r\n\r\n2\r00:00:04,000 --> 00:00:05,000\r{\\i1}Old Mac CR{\\i0}\r"
	vtt := player.RenderVTT(srt, 0)
	if !strings.HasPrefix(vtt, "WEBVTT\n\n1\n") {
		t.Fatalf("BOM must be stripped before the first cue, got:\n%q", vtt)
	}
	if strings.Contains(vtt, "\ufeff") || strings.Contains(vtt, "\r") {
		t.Fatalf("BOM/CR leaked into output:\n%q", vtt)
	}
	if !strings.Contains(vtt, "00:00:01.500 --> 01:02:03.250") {
		t.Fatalf("1-digit hours / short ms not normalized:\n%s", vtt)
	}
	if strings.Contains(vtt, "{\\") {
		t.Fatalf("SSA override tags must be stripped:\n%s", vtt)
	}
	if !strings.Contains(vtt, "<i>Line one\nline two</i>") {
		t.Fatalf("multi-line HTML tags must be preserved for WebVTT:\n%s", vtt)
	}
	if !strings.Contains(vtt, "00:00:04.000 --> 00:00:05.000\nOld Mac CR\n") {
		t.Fatalf("lone CR line endings not handled:\n%s", vtt)
	}

	// Lines longer than bufio's 64 KiB default must not silently truncate the rest of the file.
	long := strings.Repeat("x", 100<<10)
	vtt = player.RenderVTT("1\n00:00:01,000 --> 00:00:02,000\n"+long+"\n\n2\n00:00:03,000 --> 00:00:04,000\nafter\n", 0)
	if !strings.Contains(vtt, "after") {
		t.Fatalf("cues after a very long line were dropped")
	}

	// Huge offsets are clamped instead of overflowing int64.
	vtt = player.RenderVTT("00:00:01,000 --> 00:00:02,000\n", 1<<62)
	if !strings.Contains(vtt, "24:00:01.000 --> 24:00:02.000") {
		t.Fatalf("offset not clamped to 24h:\n%s", vtt)
	}
	vtt = player.RenderVTT("00:00:01,000 --> 00:00:02,000\n", -(1 << 62))
	if !strings.Contains(vtt, "00:00:00.000 --> 00:00:00.000") {
		t.Fatalf("negative offset not clamped at zero:\n%s", vtt)
	}
}

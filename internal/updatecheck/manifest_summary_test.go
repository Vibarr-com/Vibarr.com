package updatecheck

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestManifestSummaryIsPlainVisibleText(t *testing.T) {
	raw := []byte(`{"latest_version":"1.0.0","summary":"Safe\u202e txt.exe\u2066 a\u200bb\u2028c\u0085d\ufeffe \u061c<b>bold</b>"}`)
	m, err := ParseAndValidateManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := "Safe txt.exe ab cde <b>bold</b>"
	if m.Summary != want {
		t.Errorf("summary = %q, want %q", m.Summary, want)
	}

	long := []byte(`{"latest_version":"1.0.0","summary":"` + strings.Repeat("é", 4000) + `"}`)
	m, err = ParseAndValidateManifest(long)
	if err != nil {
		t.Fatal(err)
	}
	if n := utf8.RuneCountInString(m.Summary); n != 500 {
		t.Errorf("long summary kept %d characters, want 500", n)
	}
}

package metadata

import (
	"context"
	"testing"
)

func TestTMDBLocaleAndContext(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "en-US"},
		{"en", "en-US"},
		{"DE", "de-DE"},
		{"de-DE", "de-DE"},
		{"es", "es-ES"},
		{"fr", "fr-FR"},
		{"pt", "pt-BR"},
		{"it", "it-IT"},
		{"nl", "nl-NL"},
		{"ja", "ja-JP"},
		{"xx-INVALID;DROP TABLE", "en-US"},
	}
	for _, tc := range cases {
		if got := TMDBLocale(tc.in); got != tc.want {
			t.Fatalf("TMDBLocale(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	base := context.Background()
	if got := languageFromContext(base); got != "en-US" {
		t.Fatalf("default languageFromContext = %q, want en-US", got)
	}
	ctxDE := WithLanguage(base, "de")
	if got := languageFromContext(ctxDE); got != "de-DE" {
		t.Fatalf("WithLanguage(de) = %q, want de-DE", got)
	}
}

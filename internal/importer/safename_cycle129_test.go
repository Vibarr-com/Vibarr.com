package importer

import (
	"strings"
	"testing"
)

func TestCycle129SafeNameStripsLeadingDotsToPreventHiddenUnixPaths(t *testing.T) {
	cases := map[string]string{
		".hack//SIGN":            "hack SIGN",
		"...And Justice for All": "And Justice for All",
		".45":                    "45",
		"...   ...":              "Untitled",
		"CON.txt":                "_CON.txt",
		"  .hidden.folder.  ":    "hidden.folder",
	}
	for in, want := range cases {
		got := SafeName(in)
		if got != want {
			t.Errorf("SafeName(%q) = %q, want %q", in, got, want)
		}
		if strings.HasPrefix(got, ".") {
			t.Errorf("SafeName(%q) = %q must never start with '.'", in, got)
		}
	}
}

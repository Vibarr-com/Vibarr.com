package importer

import "testing"

func TestSafeNamePrefixesDeviceNamesWithSpaceBeforeExtension(t *testing.T) {
	cases := map[string]string{
		"CON .mkv":  "_CON .mkv",
		"nul .srt":  "_nul .srt",
		"COM¹":      "_COM¹",
		"LPT³.txt":  "_LPT³.txt",
		"Console":   "Console",
		"CONCERT":   "CONCERT",
		"COM10.mkv": "COM10.mkv",
	}
	for in, want := range cases {
		if got := SafeName(in); got != want {
			t.Errorf("SafeName(%q) = %q, want %q", in, got, want)
		}
	}
}

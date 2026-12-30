package importer

import (
	"path"
	"strings"
	"testing"
	"unicode/utf16"
)

// Every path component BuildTarget produces must be a legal file name on Windows, macOS and Linux.
func assertPortableComponents(t *testing.T, rel string) {
	t.Helper()
	for _, comp := range strings.Split(rel, "/") {
		if comp == "" || comp == "." || comp == ".." {
			t.Fatalf("empty or relative component in %q", rel)
		}
		if len(comp) > 255 || len(utf16.Encode([]rune(comp))) > 255 {
			t.Fatalf("component longer than 255 bytes/UTF-16 units in %q", rel)
		}
		if strings.ContainsAny(comp, "<>:\"\\|?*") {
			t.Fatalf("illegal Windows character in component %q of %q", comp, rel)
		}
		for _, r := range comp {
			if r < 0x20 || r == 0x7f {
				t.Fatalf("control character in component %q of %q", comp, rel)
			}
		}
		if strings.HasSuffix(comp, ".") || strings.HasSuffix(comp, " ") || strings.HasPrefix(comp, " ") {
			t.Fatalf("component %q of %q starts or ends with a space or dot", comp, rel)
		}
		stem := strings.ToUpper(strings.TrimSpace(strings.SplitN(comp, ".", 2)[0]))
		if windowsReservedNames[stem] {
			t.Fatalf("reserved Windows device name in component %q of %q", comp, rel)
		}
	}
}

func TestBuildTargetComponentsArePortable(t *testing.T) {
	titles := []string{
		"CON", "con", "NUL", "nul.avi", "PRN", "AUX", "COM1", "com9", "LPT1", "LPT1.5",
		"Trailing dots...", "Trailing spaces   ", "   Leading spaces", "...Leading dots", ".hidden",
		`a<b>c:d"e/f\g|h?i*j`, "Tab\tand\nnewline\x00nul\x7f", "..", ".", "", " . ",
		"What If...?", "Who Framed Roger Rabbit?", "Face/Off", "AC/DC: Let There Be Rock",
		strings.Repeat("Long ", 80), strings.Repeat("映画", 80), strings.Repeat("🎬", 90), strings.Repeat("é", 100),
	}
	for _, title := range titles {
		for _, tgt := range []Target{
			{Kind: "movie", Title: title, Year: 1999, SlotLabel: "4K: HDR/DV?", Ext: ".mkv"},
			{Kind: "movie", Title: title, Ext: ".mp4"},
			{Kind: "episode", Title: title, Season: 1, Episode: 2, Ext: ".mkv"},
			{Kind: "episode", Title: title, Season: 0, Episode: 1, EpisodeEnd: 2, Ext: ".mkv"},
			{Kind: "generic", ReleaseName: title + ".mkv", Ext: ".mkv"},
		} {
			rel, err := BuildTarget(tgt)
			if err != nil {
				t.Fatalf("BuildTarget(%q, %s): %v", title, tgt.Kind, err)
			}
			assertPortableComponents(t, rel)
		}
	}
}

// Truncating an over-long title must never cut off the part of the file name that tells files of the
// same title apart: the episode number, or the year and version label of a movie.
func TestBuildTargetKeepsDistinguishingSuffixForLongTitles(t *testing.T) {
	for _, title := range []string{strings.Repeat("Long ", 80), strings.Repeat("映画", 80), strings.Repeat("x", 118)} {
		e1, err := BuildTarget(Target{Kind: "episode", Title: title, Season: 1, Episode: 1, Ext: ".mkv"})
		if err != nil {
			t.Fatal(err)
		}
		e2, _ := BuildTarget(Target{Kind: "episode", Title: title, Season: 1, Episode: 2, Ext: ".mkv"})
		multi, _ := BuildTarget(Target{Kind: "episode", Title: title, Season: 1, Episode: 3, EpisodeEnd: 4, Ext: ".mkv"})
		if e1 == e2 {
			t.Fatalf("episodes 1 and 2 of a long title share one file name: %q", e1)
		}
		if !strings.HasSuffix(e1, " - S01E01.mkv") || !strings.HasSuffix(e2, " - S01E02.mkv") || !strings.HasSuffix(multi, " - S01E03-E04.mkv") {
			t.Fatalf("episode number lost from long-title file names: %q / %q / %q", e1, e2, multi)
		}

		hd, _ := BuildTarget(Target{Kind: "movie", Title: title, Year: 1999, SlotLabel: "HD", Ext: ".mkv"})
		uhd, _ := BuildTarget(Target{Kind: "movie", Title: title, Year: 1999, SlotLabel: "4K", Ext: ".mkv"})
		remake, _ := BuildTarget(Target{Kind: "movie", Title: title, Year: 2020, SlotLabel: "HD", Ext: ".mkv"})
		if hd == uhd {
			t.Fatalf("two versions of a long-titled movie share one file name: %q", hd)
		}
		if path.Dir(hd) == path.Dir(remake) {
			t.Fatalf("1999 and 2020 movies with the same long title share one folder: %q", path.Dir(hd))
		}
		if !strings.HasSuffix(hd, " (1999) - [HD].mkv") || !strings.HasSuffix(path.Dir(hd), " (1999)") {
			t.Fatalf("year or version label lost from long-title movie path: %q", hd)
		}
		for _, rel := range []string{e1, e2, multi, hd, uhd, remake} {
			assertPortableComponents(t, rel)
			for _, comp := range strings.Split(rel, "/") {
				if len(comp) > 130 {
					t.Fatalf("component grew past the name budget (%d bytes): %q", len(comp), comp)
				}
			}
		}
	}
}

// Ordinary titles keep exactly the names they always had.
func TestBuildTargetShortTitlesUnchanged(t *testing.T) {
	cases := map[string]Target{
		"Movies/Dune Part Two (2024)/Dune Part Two (2024) - [4K DV Remux].mkv": {Kind: "movie", Title: "Dune: Part Two", Year: 2024, SlotLabel: "4K DV Remux", Ext: ".mkv"},
		"Movies/Tenet/Tenet.mp4":                          {Kind: "movie", Title: "Tenet", Ext: ".mp4"},
		"TV/Severance/Season 02/Severance - S02E03.mkv":   {Kind: "episode", Title: "Severance", Season: 2, Episode: 3, Ext: ".mkv"},
		"TV/Lab Show/Season 02/Lab Show - S02E03-E04.mkv": {Kind: "episode", Title: "Lab Show", Season: 2, Episode: 3, EpisodeEnd: 4, Ext: ".mkv"},
		"TV/_CON/Season 01/_CON - S01E01.mkv":             {Kind: "episode", Title: "CON", Season: 1, Episode: 1, Ext: ".mkv"},
	}
	for want, tgt := range cases {
		if got, err := BuildTarget(tgt); err != nil || got != want {
			t.Fatalf("BuildTarget(%+v) = %q, %v; want %q", tgt, got, err, want)
		}
	}
}

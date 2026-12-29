package scanner

import "testing"

func TestBracketTagGluedToTheTitleIsNotPartOfIt(t *testing.T) {
	cases := map[string]struct {
		title string
		year  int
	}{
		"Movies/Tears of Steel[SHORT] 2012.mkv":      {"Tears of Steel", 2012},
		"Movies/Tears of Steel [SHORT] (2012).mkv":   {"Tears of Steel", 2012},
		"Movies/Sintel[2010].mkv":                    {"Sintel", 2010},
		"Movies/Big Buck Bunny(2008)[1080p].mkv":     {"Big Buck Bunny", 2008},
		"Movies/Night of the Living Dead (1968).mkv": {"Night of the Living Dead", 1968},
	}
	for rel, want := range cases {
		got := ParseFilename(rel, 700<<20)
		if got.Title != want.title || got.Year != want.year {
			t.Errorf("%s: got %q (%d), want %q (%d)", rel, got.Title, got.Year, want.title, want.year)
		}
	}
}

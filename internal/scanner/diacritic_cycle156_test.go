package scanner

import "testing"

func TestCycle156DiacriticsNFDAndUnicodePunctuationMatching(t *testing.T) {
	cases := []struct {
		name string
		a, b string
		want bool
	}{
		{"NFC French accent", "Amélie", "Amelie", true},
		{"NFD macOS decomposed accent", "Ame\u0301lie", "Amelie", true},
		{"Middle dot WALL-E", "WALL·E", "WALL-E", true},
		{"Curly apostrophe", "Schindler’s List", "Schindlers List", true},
		{"En-dash vs hyphen", "Spider–Man", "Spider-Man", true},
		{"Icelandic eth/thorn", "Ríkið", "Rikid", true},
		{"Polish/Czech diacritics", "Częstochowa", "Czestochowa", true},
		{"Unrelated titles stay distinct", "Amélie", "Shrek", false},
	}
	for _, tc := range cases {
		if got := sameMovieTitle(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: sameMovieTitle(%q, %q) = %v, want %v", tc.name, tc.a, tc.b, got, tc.want)
		}
	}

	// End-to-end ParseFilename reconciliation: NFD accented folder inherits year for yearless ASCII filename.
	p := ParseFilename("Movies/Ame\u0301lie (2001)/Amelie.1080p.BluRay.mkv", 0)
	if p.Kind != KindMovie || p.Year != 2001 {
		t.Fatalf("NFD movie folder reconciliation failed: %+v", p)
	}
	pWallE := ParseFilename("Movies/WALL·E (2008)/WALL.E.2160p.UHD.mkv", 0)
	if pWallE.Kind != KindMovie || pWallE.Year != 2008 {
		t.Fatalf("Unicode middle-dot movie folder reconciliation failed: %+v", pWallE)
	}
}

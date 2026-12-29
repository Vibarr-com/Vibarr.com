package importer

import "testing"

func TestCycle156AccentedMovieNotFalsePositiveUnrelatedMedia(t *testing.T) {
	// Accented movie ("Amélie", NFC or macOS NFD) vs ASCII extracted filename with a 2-year edition/remaster year tag
	// must NOT false-positive as ErrUnrelatedMedia due to splitting on 'é'.
	if reason := detectUnrelatedMovieFile("Amelie.2003.Remastered.1080p.mkv", "Amélie", 2001, "Amelie.2001.1080p.BluRay", 4<<30); reason != "" {
		t.Fatalf("NFC accented movie false-positived as unrelated media: %s", reason)
	}
	if reason := detectUnrelatedMovieFile("Ame\u0301lie.2003.Remastered.1080p.mkv", "Amelie", 2001, "Amelie.2001.1080p.BluRay", 4<<30); reason != "" {
		t.Fatalf("NFD accented movie false-positived as unrelated media: %s", reason)
	}
	// Genuine unrelated movie must still be held for review!
	if reason := detectUnrelatedMovieFile("Shrek.2.2004.1080p.mkv", "Amélie", 2001, "Amelie.2001.1080p.BluRay", 4<<30); reason == "" {
		t.Fatalf("expected genuinely unrelated movie Shrek 2 to still be held for review")
	}
}

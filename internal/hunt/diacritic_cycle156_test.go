package hunt

import "testing"

func TestCycle156NFDDiacriticsAndNordicIdentityMatching(t *testing.T) {
	// NFD macOS decomposed accent ("Ame\u0301lie") must not split into ["ame", "lie"].
	ok, reason := MatchIdentity("Amelie.2001.1080p.BluRay.x264-GRP", TargetIdentity{
		Kind:  TargetMovieSlot,
		Title: "Ame\u0301lie",
		Year:  2001,
	})
	if !ok {
		t.Fatalf("expected NFD Amelie to match ASCII release, rejected: %s", reason)
	}

	// Icelandic diacritics (Sonarr CleanTitle issue: Ríkið -> Rikid).
	ok2, reason2 := MatchIdentity("Rikid.S01E01.1080p.WEB-DL-GRP", TargetIdentity{
		Kind:    TargetEpisode,
		Title:   "Ríkið",
		Season:  1,
		Episode: 1,
	})
	if !ok2 {
		t.Fatalf("expected Icelandic Ríkið to match ASCII release Rikid, rejected: %s", reason2)
	}
}

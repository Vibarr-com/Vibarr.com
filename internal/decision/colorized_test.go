package decision

import "testing"

// A colorized version is a different cut of a black-and-white film: it is named as an edition and ranks
// below the original of the same quality.
func TestColorizedVersionRanksBelowOriginal(t *testing.T) {
	p := Parse("Plan.9.From.Outer.Space.1959.Colorized.Version.1080p.BluRay.x264-PHOBOS", 6.9)
	if p.Edition != "Colorized" {
		t.Fatalf("edition = %q, want Colorized", p.Edition)
	}
	if e := Parse("Night.of.the.Living.Dead.1968.DVDRip.COLOURISED.XviD-iLS", 0.7).Edition; e != "Colorized" {
		t.Fatalf("edition = %q, want Colorized", e)
	}
	prof, _ := FindProfile("1080p-direct")
	ranked := Rank([]CandidateInput{
		{Title: "Plan.9.From.Outer.Space.1959.Colorized.Version.1080p.BluRay.x264-PHOBOS", SizeGB: 1.2},
		{Title: "Plan.9.From.Outer.Space.1959.1080p.BluRay.x264-PHOBOS", SizeGB: 7.8},
	}, prof)
	if ranked[0].Release.Edition == "Colorized" {
		t.Fatalf("colorized version ranked first (%d vs %d)", ranked[0].Score, ranked[1].Score)
	}
	if !ranked[1].Accepted {
		t.Fatalf("colorized version must stay grabbable, got rejected")
	}
}

package decision

import "testing"

func TestTrailerAndFeaturetteRejectedWithoutFalsePositives(t *testing.T) {
	prof, _ := FindProfile("1080p-direct") // 1080p-direct (rejects "sample")

	// Trailers and featurettes in the technical tail must be flagged & rejected.
	for _, title := range []string{
		"Dune.Part.Two.2024.1080p.WEB-DL.Trailer-GRP",
		"Dune.Part.Two.2024.1080p.BluRay.Featurette-GRP",
		"Dune.Part.Two.2024.1080p.WEB-DL.Sample-GRP",
	} {
		parsed := Parse(title, 0.25)
		eval := Evaluate(parsed, prof)
		if eval.Accepted {
			t.Errorf("expected %q to be rejected (flags=%v), got accepted score=%d", title, parsed.Flags, eval.Score)
		}
	}

	// Legitimate title containing "Trailer" before the year/tech tail must NOT be flagged as a sample.
	legit := Parse("Trailer.Park.Boys.2001.S01E01.1080p.WEB-DL.x264-GRP", 1.2)
	eval := Evaluate(legit, prof)
	if !eval.Accepted {
		t.Errorf("legitimate show with 'Trailer' in title was wrongly rejected: flags=%v reasons=%v", legit.Flags, eval.Reasons)
	}
}

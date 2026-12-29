package decision

import "testing"

// A later fix of the same release must outscore and outrank the fix it replaces,
// whichever way the two names happen to sort.
func TestLaterRevisionOutranksEarlierOne(t *testing.T) {
	ladders := [][]string{
		{
			"Movie.Title.2021.1080p.BluRay.x264-GRP",
			"Movie.Title.2021.REPACK.1080p.BluRay.x264-GRP",
			"Movie.Title.2021.REPACK2.1080p.BluRay.x264-GRP",
			"Movie.Title.2021.REPACK3.1080p.BluRay.x264-GRP",
		},
		{
			"Show.Name.S01E05.1080p.WEB.h264-GRP",
			"Show.Name.S01E05.PROPER.1080p.WEB.h264-GRP",
			"Show.Name.S01E05.PROPER2.1080p.WEB.h264-GRP",
			"Show.Name.S01E05.PROPER3.1080p.WEB.h264-GRP",
		},
		{
			"[Kaede] Show Name - 12 (1080p) [ABCD0001]",
			"[Kaede] Show Name - 12v2 (1080p) [ABCD0001]",
			"[Kaede] Show Name - 12v3 (1080p) [ABCD0001]",
			"[Kaede] Show Name - 12v4 (1080p) [ABCD0001]",
		},
		{
			"Movie.Title.2021.2160p.WEB-DL.DDP5.1.HDR.H.265-GRP",
			"Movie.Title.2021.PROPER.2160p.WEB-DL.DDP5.1.HDR.H.265-GRP",
			"Movie.Title.2021.REAL.PROPER.2160p.WEB-DL.DDP5.1.HDR.H.265-GRP",
		},
	}
	for _, prof := range allTestProfiles() {
		for _, ladder := range ladders {
			for i := 1; i < len(ladder); i++ {
				lo, hi := ladder[i-1], ladder[i]
				pl, ph := Parse(lo, 4), Parse(hi, 4)
				if ph.Revision <= pl.Revision {
					t.Errorf("%q revision %d is not above %q revision %d", hi, ph.Revision, lo, pl.Revision)
				}
				vl, vh := Evaluate(pl, prof), Evaluate(ph, prof)
				if !vl.Accepted || !vh.Accepted {
					continue
				}
				if vh.Score <= vl.Score {
					t.Errorf("%s: %q scores %d, not above %q at %d", prof.ID, hi, vh.Score, lo, vl.Score)
				}
				for _, pool := range [][]CandidateInput{
					{{Title: lo, SizeGB: 4}, {Title: hi, SizeGB: 4}},
					{{Title: hi, SizeGB: 4}, {Title: lo, SizeGB: 4}},
				} {
					if got := Rank(pool, prof)[0].Release.Raw; got != hi {
						t.Errorf("%s: %q ranked above its later fix %q", prof.ID, got, hi)
					}
				}
			}
		}
	}
}

// An episode title that only ends in the letters of a fix tag is not a fix release.
func TestEpisodeTitleEndingInFixLettersIsNotAFix(t *testing.T) {
	if p := Parse("Show.Name.S01E01.Improper.1080p.WEB.h264-GRP", 2); len(p.Flags) != 0 || p.Revision != 1 {
		t.Errorf("title word read as a fix tag: flags %v revision %d", p.Flags, p.Revision)
	}
	if p := Parse("Show.Name.S01E01.Surreal.PROPER.1080p.WEB.h264-GRP", 2); containsSlice(p.Flags, "real") || p.Revision != 2 {
		t.Errorf("PROPER after a title word: flags %v revision %d, want a plain PROPER", p.Flags, p.Revision)
	}
	if p := Parse("Show.Name.S01E01.REAL.PROPER.1080p.WEB.h264-GRP", 2); !containsSlice(p.Flags, "real") || p.Revision != 3 {
		t.Errorf("REAL.PROPER: flags %v revision %d", p.Flags, p.Revision)
	}
}

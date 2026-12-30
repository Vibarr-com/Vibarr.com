package decision

import "testing"

func TestHardsubSpellingsAreBurnedInSubtitles(t *testing.T) {
	prof, _ := FindProfile(DefaultProfileID)
	for _, title := range []string{
		"Movie.2024.1080p.WEB-DL.Hardsub.x264-GRP",
		"Movie.2024.1080p.WEBRip.HardSubs.x264-GRP",
		"Movie.2024.720p.WEB.Hard-Subbed.x264-GRP",
		"Movie.2024.1080p.WEB-DL.HARD.SUBS.x264-GRP",
		"Show.S01E02.1080p.WEB.H264.HardSub.ITA-GRP",
	} {
		v := Evaluate(Parse(title, 2), prof)
		if !containsSlice(v.Release.Flags, "hardcoded_subs") || v.Accepted {
			t.Errorf("%s: flags=%v accepted=%v, want hardcoded_subs and rejected", title, v.Release.Flags, v.Accepted)
		}
	}
	for _, title := range []string{
		"Movie.2024.1080p.WEB-DL.Subbed.x264-GRP",
		"Hard.Target.1993.1080p.BluRay.x264-GRP",
		"Movie.2024.1080p.BluRay.x264-HARDSUBMARINE",
	} {
		if p := Parse(title, 2); containsSlice(p.Flags, "hardcoded_subs") {
			t.Errorf("%s: flagged as burned-in subtitles", title)
		}
	}
}

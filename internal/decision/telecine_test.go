package decision

import "testing"

func TestTelecineAndPreDVDReleasesAreRejected(t *testing.T) {
	prof, _ := FindProfile(DefaultProfileID)
	for _, title := range []string{
		"Movie.2024.TC.x264-GRP",
		"Movie.2024.1080p.TC.x264-GRP",
		"Movie 2024 720p TC AAC",
		"Movie.2024.1080p.Pre-DVD.x264",
		"Movie.2024.PreDVDRip.x264-GRP",
		"Movie.2024.1080p.WEBSCREENER.x264",
		"Movie.2024.WEB-SCR.x264-GRP",
	} {
		if v := Evaluate(Parse(title, 2), prof); v.Accepted {
			t.Errorf("%s accepted (flags %v)", title, v.Release.Flags)
		}
	}
	for _, title := range []string{
		"TC.2024.1080p.WEB-DL.x264-GRP",
		"Movie.2024.1080p.WEB-DL.x264-TC",
		"Movie.2024.1080p.DVDRip.x264-GRP",
	} {
		if v := Evaluate(Parse(title, 2), prof); !v.Accepted {
			t.Errorf("%s rejected: %s", title, firstNegative(v))
		}
	}
}

func firstNegative(v DecisionVerdict) string {
	for _, r := range v.Reasons {
		if r.Impact < 0 {
			return r.Detail
		}
	}
	return ""
}

package decision

import "testing"

func TestFallbackResolutionBeatsAlphabeticalTieWhenPreferredMissing(t *testing.T) {
	prof := IntentProfile{
		Name:             "1080p Target",
		AllowedRes:       []string{"2160p", "1080p", "720p", "480p"},
		PreferredRes:     "1080p",
		PreferredSources: []string{"web-dl"},
	}

	// "480p" sorts before "720p" and "2160p" alphabetically, so without proximity scoring 480p would win.
	v480 := Evaluate(Parse("Movie.2020.480p.WEB-DL.x264-GRP", 1.5), prof)
	v720 := Evaluate(Parse("Movie.2020.720p.WEB-DL.x264-GRP", 2.5), prof)
	v2160 := Evaluate(Parse("Movie.2020.2160p.WEB-DL.x264-GRP", 10.0), prof)
	v1080 := Evaluate(Parse("Movie.2020.1080p.WEB-DL.x264-GRP", 4.0), prof)

	if !v480.Accepted || !v720.Accepted || !v2160.Accepted || !v1080.Accepted {
		t.Fatalf("expected all allowed resolutions accepted: 480=%v 720=%v 2160=%v 1080=%v", v480.Accepted, v720.Accepted, v2160.Accepted, v1080.Accepted)
	}
	if v720.Score <= v480.Score {
		t.Fatalf("expected 720p (%d) to outrank 480p (%d) when target is 1080p", v720.Score, v480.Score)
	}
	if v2160.Score <= v720.Score {
		t.Fatalf("expected 2160p (%d) to break equidistant tie over 720p (%d)", v2160.Score, v720.Score)
	}
	if v1080.Score <= v2160.Score {
		t.Fatalf("expected preferred 1080p (%d) to outrank 2160p (%d)", v1080.Score, v2160.Score)
	}
}

func TestHigherStandaloneVersionRevisionsOutrankV3(t *testing.T) {
	prof := IntentProfile{
		Name:             "1080p Target",
		AllowedRes:       []string{"1080p"},
		PreferredRes:     "1080p",
		PreferredSources: []string{"web-dl"},
	}

	v2 := Evaluate(Parse("Show.S01E01.1080p.WEB-DL.v2.H264-GRP", 2.0), prof)
	v3 := Evaluate(Parse("Show.S01E01.1080p.WEB-DL.v3.H264-GRP", 2.0), prof)
	v4 := Evaluate(Parse("Show.S01E01.1080p.WEB-DL.v4.H264-GRP", 2.0), prof)

	if v3.Score <= v2.Score {
		t.Fatalf("expected v3 (%d) > v2 (%d)", v3.Score, v2.Score)
	}
	if v4.Score <= v3.Score {
		t.Fatalf("expected v4 (%d) > v3 (%d)", v4.Score, v3.Score)
	}
}

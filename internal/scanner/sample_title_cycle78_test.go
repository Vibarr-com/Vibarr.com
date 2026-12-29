package scanner_test

import (
	"testing"

	"github.com/vibarr/vibarr/internal/scanner"
)

func TestIsSampleOrExtraPathPreservesRealTitlesAndSkipsRealExtras(t *testing.T) {
	keep := []string{
		"TV/Trailer Park Boys/Season 01/Trailer.Park.Boys.S01E01.1080p.WEB-DL.mkv",
		"Movies/The Interview (2014)/The.Interview.2014.1080p.BluRay.x264.mkv",
		"Movies/Interview with the Vampire (1994)/Interview.with.the.Vampire.1994.2160p.REMUX.mkv",
		"TV/Interview with the Vampire/Season 01/Interview.with.the.Vampire.S01E01.1080p.mkv",
		"TV/Extras/Season 01/Extras.S01E01.1080p.WEB-DL.mkv",
		"Movies/Extra Ordinary (2019)/Extra.Ordinary.2019.1080p.WEB-DL.mkv",
		"Movies/The Extra Man (2010)/The.Extra.Man.2010.720p.BluRay.mkv",
		"Trailer.Park.Boys.S01.1080p.WEB-DL",
	}
	for _, p := range keep {
		if skip, reason := scanner.IsSampleOrExtraPath(p, false); skip {
			t.Errorf("IsSampleOrExtraPath(%q) = skip(%q), want keep", p, reason)
		}
	}

	skipCases := []string{
		"Movies/Dune (2021)/dune-sample.mkv",
		"Movies/Dune (2021)/sample-dune.2021.1080p.mkv",
		"Movies/Dune (2021)/Dune.2021.1080p.BluRay.SAMPLE-GRP.mkv",
		"Movies/Dune (2021)/Dune.2021-trailer.mp4",
		"Movies/Dune (2021)/Dune.2021.Official.Trailer.1080p.mp4",
		"Movies/Dune (2021)/Dune.2021.Cast.Interview.1080p.mkv",
		"Movies/Dune (2021)/Dune.2021-behindthescenes.mkv",
		"Movies/Dune (2021)/Dune.2021.Deleted.Scenes.1080p.mkv",
		"Movies/Dune (2021)/Dune.2021-featurette.mkv",
		"Movies/Trailers/dune-trailer.mp4",
		"Movies/Dune (2021)/Extras/making-of.mkv",
		"Movies/Dune (2021)/Sample/clip.mkv",
		"Sample",
		"Extras",
	}
	for _, p := range skipCases {
		if skip, _ := scanner.IsSampleOrExtraPath(p, false); !skip {
			t.Errorf("IsSampleOrExtraPath(%q) = keep, want skip", p)
		}
	}
}

package scanner_test

import (
	"testing"

	"github.com/vibarr/vibarr/internal/scanner"
)

func TestCycle122EpisodeTitleWordsNotFalsePositiveSkippedAsSamples(t *testing.T) {
	keep := []string{
		"TV/The Office/Season 05/The.Office.S05E01.The.Interview.1080p.WEB-DL.DDP5.1.H.264-NTb.mkv",
		"TV/House/Season 02/House.S02E05.Proof.1080p.BluRay.x264-GRP.mkv",
		"TV/Black Mirror/Season 04/Black.Mirror.S04E01.Teaser.2160p.WEB-DL.HEVC.mkv",
		"TV/Modern Family/Season 03/Modern.Family.S03E07.The.Extra.1080p.WEB-DL.mkv",
		"TV/Show/Season 01/Show.S01E02.Trailer.Trash.720p.HDTV.x264.mkv",
		"TV/Show/Season 01/Show.1x05.The.Interview.720p.WEB-DL.mkv",
		"Show.S01E02.1080p.WEB-DL/32d0d33e168a4681a962f703c7608999.mkv",
	}
	for _, p := range keep {
		if skip, reason := scanner.IsSampleOrExtraPath(p, false); skip {
			t.Errorf("IsSampleOrExtraPath(%q) = skip(%q), want keep", p, reason)
		}
	}

	skipCases := []string{
		"TV/The Office/Season 05/The.Office.S05E01.The.Interview.1080p.WEB-DL.SAMPLE-NTb.mkv",
		"TV/The Office/Season 05/The.Office.S05E01.1080p.WEB-DL-sample.mkv",
		"TV/The Office/Season 05/The.Office.S05E01.1080p.WEB-DL.Trailer-GRP.mkv",
		"TV/The Office/Season 05/The.Office.S05E01.Behind.The.Scenes.1080p.WEB-DL.mkv",
		"TV/The Office/Season 05/The.Office.S05E01.Deleted.Scenes.1080p.BluRay.mkv",
		"TV/The Office/Season 05/The.Office.S05E01.Featurette.1080p.BluRay.mkv",
		"TV/The Office/Season 05/The.Office.S05E01.Sample.1080p.WEB-DL.mkv",
	}
	for _, p := range skipCases {
		if skip, _ := scanner.IsSampleOrExtraPath(p, false); !skip {
			t.Errorf("IsSampleOrExtraPath(%q) = keep, want skip", p)
		}
	}
}

package scanner

import "testing"

func TestCycle146SpacedSeasonEpisodeAndWordEpisodeNotSeasonPack(t *testing.T) {
	cases := []struct {
		path      string
		wantTitle string
		wantS     int
		wantE     int
		wantEnd   int
	}{
		{"Severance - S01 - E05 - 1080p.WEB-DL.mkv", "Severance", 1, 5, 0},
		{"Severance - S01 E06 1080p.WEB-DL.mkv", "Severance", 1, 6, 0},
		{"Severance - Season 1 Episode 5 1080p.mkv", "Severance", 1, 5, 0},
		{"Severance - Season 01 - Episode 05-06 1080p.mkv", "Severance", 1, 5, 6},
		{"TV/Space 1999 (1975)/Space 1999 - Season 1 Episode 2.mkv", "Space 1999", 1, 2, 0},
	}
	for _, tc := range cases {
		p := ParseFilename(tc.path, 0)
		if p.Kind != KindEpisode || p.IsSeasonPack || p.Title != tc.wantTitle || p.Season != tc.wantS || p.Episode != tc.wantE || p.EpisodeEnd != tc.wantEnd {
			t.Errorf("ParseFilename(%q) = %+v, want ep %q S%02dE%02d-%02d (IsSeasonPack=false)",
				tc.path, p, tc.wantTitle, tc.wantS, tc.wantE, tc.wantEnd)
		}
	}

	// Episode title containing "Interview" after spelled-out Season/Episode must NOT be skipped as an extra.
	if skip, reason := IsSampleOrExtraPath("The.Office.Season.05.Episode.01.The.Interview.1080p.WEB-DL.mkv", false); skip {
		t.Fatalf("expected episode titled 'The Interview' not to be flagged as extra, got skip reason=%q", reason)
	}
}

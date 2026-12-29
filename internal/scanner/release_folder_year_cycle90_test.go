package scanner

import "testing"

func TestParseFilenameReleaseSeasonFolderAndLeadingYears(t *testing.T) {
	cases := []struct {
		name       string
		path       string
		wantKind   Kind
		wantTitle  string
		wantYear   int
		wantSeason int
		wantEp     int
		wantEpEnd  int
	}{
		{
			name:       "bare number inside S01 release folder",
			path:       "Severance.S01.1080p.WEB-DL-GRP/01.mkv",
			wantKind:   KindEpisode,
			wantTitle:  "Severance",
			wantSeason: 1,
			wantEp:     1,
		},
		{
			name:       "Episode prefix inside Season release folder",
			path:       "Andor.Season.2.2160p.WEB-DL/Episode 03 - Reckoning.mkv",
			wantKind:   KindEpisode,
			wantTitle:  "Andor",
			wantSeason: 2,
			wantEp:     3,
		},
		{
			name:       "multi-ep range inside S01 release folder",
			path:       "Lost.S01.1080p.BluRay/E01-E02.mkv",
			wantKind:   KindEpisode,
			wantTitle:  "Lost",
			wantSeason: 1,
			wantEp:     1,
			wantEpEnd:  2,
		},
		{
			name:      "leading bracketed year on movie",
			path:      "[2021] Dune 2160p WEB-DL.mkv",
			wantKind:  KindMovie,
			wantTitle: "Dune",
			wantYear:  2021,
		},
		{
			name:      "leading parenthesized year on movie",
			path:      "(1999) The Matrix 1080p BluRay.mkv",
			wantKind:  KindMovie,
			wantTitle: "The Matrix",
			wantYear:  1999,
		},
		{
			name:       "leading parenthesized year on TV episode",
			path:       "(2022) Severance S01E04 1080p WEB-DL.mkv",
			wantKind:   KindEpisode,
			wantTitle:  "Severance",
			wantYear:   2022,
			wantSeason: 1,
			wantEp:     4,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseFilename(tc.path, 2<<30)
			if got.Kind != tc.wantKind || got.Title != tc.wantTitle || got.Year != tc.wantYear ||
				got.Season != tc.wantSeason || got.Episode != tc.wantEp || got.EpisodeEnd != tc.wantEpEnd {
				t.Fatalf("ParseFilename(%q) = %+v, want kind=%s title=%q year=%d S%dE%d-%d",
					tc.path, got, tc.wantKind, tc.wantTitle, tc.wantYear, tc.wantSeason, tc.wantEp, tc.wantEpEnd)
			}
		})
	}
}

func TestIsSkippedDirNameNASAndExtras(t *testing.T) {
	skip := []string{"@eaDir", "$RECYCLE.BIN", "#recycle", "@Recycle", "System Volume Information", "lost+found", "Samples", "Featurettes", ".hidden"}
	for _, d := range skip {
		if !IsSkippedDirName(d) {
			t.Errorf("IsSkippedDirName(%q) = false, want true", d)
		}
	}
	keep := []string{"Severance", "Season 01", "Dune (2021)", "Subs"}
	for _, d := range keep {
		if IsSkippedDirName(d) {
			t.Errorf("IsSkippedDirName(%q) = true, want false", d)
		}
	}
}

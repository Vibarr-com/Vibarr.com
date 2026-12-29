package scanner_test

import (
	"testing"

	"github.com/vibarr/vibarr/internal/scanner"
)

func TestParseFilenameObfuscatedUsenetAndSeasonDirLayouts(t *testing.T) {
	cases := []struct {
		path    string
		kind    scanner.Kind
		title   string
		year    int
		season  int
		episode int
		epEnd   int
	}{
		// Obfuscated Usenet hex / UUID / alphanumeric video filenames recover from parent folder
		{"Movies/Dune.Part.Two.2024.2160p.WEB-DL/9f8e7d6c5b4a3210fedcba9876543210.mkv", scanner.KindMovie, "Dune Part Two", 2024, 0, 0, 0},
		{"Movies/Inception (2010)/4c2f8a1e-9b3d-4e7a-8f1c-2d5e6a9b0c1d.mkv", scanner.KindMovie, "Inception", 2010, 0, 0, 0},
		{"Severance.S01/Severance.S01E02.1080p.WEB-DL/xK9mP2qR7vL4nW8jB5cT1yH6.mkv", scanner.KindEpisode, "Severance", 0, 1, 2, 0},
		// Normal single-word movie titles must NOT be treated as obfuscated
		{"Movies/Interstellar (2014)/Interstellar.mkv", scanner.KindMovie, "Interstellar", 2014, 0, 0, 0},
		// Multi-season pack folders with Season XX/01.mkv or Season XX/Episode 03.mkv
		{"TV/Black Clover/Season 01/01.mkv", scanner.KindEpisode, "Black Clover", 0, 1, 1, 0},
		{"TV/Black Clover/Season 02/Episode 03 - The Battle.mkv", scanner.KindEpisode, "Black Clover", 0, 2, 3, 0},
		{"TV/Severance/S01/E04-E05.mkv", scanner.KindEpisode, "Severance", 0, 1, 4, 5},
	}

	for _, tc := range cases {
		got := scanner.ParseFilename(tc.path, 2<<30)
		if got.Kind != tc.kind || got.Title != tc.title || got.Year != tc.year ||
			got.Season != tc.season || got.Episode != tc.episode || got.EpisodeEnd != tc.epEnd {
			t.Errorf("ParseFilename(%q) = %+v, want kind=%s title=%q year=%d S%dE%d-%d",
				tc.path, got, tc.kind, tc.title, tc.year, tc.season, tc.episode, tc.epEnd)
		}
	}
}

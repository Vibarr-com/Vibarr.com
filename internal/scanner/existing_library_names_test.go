package scanner

import "testing"

func TestExistingLibraryNamingStyles(t *testing.T) {
	cases := []struct {
		path       string
		kind       Kind
		title      string
		year       int
		season, ep int
		absolute   int
		episodeEnd int
	}{
		{"TV/One Piece/One Piece - 1071.mkv", KindEpisode, "One Piece", 0, 1, 1071, 1071, 0},
		{"Anime/One Piece/One Piece - 1071 [1080p].mkv", KindEpisode, "One Piece", 0, 1, 1071, 1071, 0},
		{"One Piece - 1071.mkv", KindEpisode, "One Piece", 0, 1, 1071, 1071, 0},
		{"Anime/Frieren/Frieren - 01 - The Journey's End.mkv", KindEpisode, "Frieren", 0, 1, 1, 1, 0},
		{"Anime/Frieren (2023)/Frieren - 05-06.mkv", KindEpisode, "Frieren", 2023, 1, 5, 5, 6},
		{"TV/The Office (US)/Season 1/01.mkv", KindEpisode, "The Office (US)", 0, 1, 1, 0, 0},
		{"TV/The Office (US)/Season 01/The Office (US) - S01E01 - Pilot.mkv", KindEpisode, "The Office (US)", 0, 1, 1, 0, 0},
		{"The Office (US) - S01E01.mkv", KindEpisode, "The Office (US)", 0, 1, 1, 0, 0},
		{"Movies/Night of the Living Dead (1968) {tmdb-10331}/Night of the Living Dead (1968) {tmdb-10331}.mkv", KindMovie, "Night of the Living Dead", 1968, 0, 0, 0, 0},
		{"Movies/Sintel (2010) [imdbid-tt1727587]/Sintel (2010) [imdbid-tt1727587] - 1080p.mkv", KindMovie, "Sintel", 2010, 0, 0, 0, 0},
		{"Movies/Blade Runner 2049 (2017)/Blade Runner 2049 (2017).mkv", KindMovie, "Blade Runner 2049", 2017, 0, 0, 0, 0},
		{"Movies/Apollo 13 (1995)/Apollo 13 - 1995.mkv", KindMovie, "Apollo 13", 1995, 0, 0, 0, 0},
		{"Movies/Ocean's Eleven (2001)/Ocean's Eleven - 2001 - 1080p.mkv", KindMovie, "Ocean's Eleven", 2001, 0, 0, 0, 0},
		{"Movies/Mission (Director's Cut)/Mission (Director's Cut).mkv", KindMovie, "Mission (Director's Cut)", 0, 0, 0, 0, 0},
	}
	for _, c := range cases {
		got := ParseFilename(c.path, 1<<30)
		if got.Kind != c.kind || got.Title != c.title || got.Year != c.year || got.Season != c.season || got.Episode != c.ep || got.Absolute != c.absolute || got.EpisodeEnd != c.episodeEnd {
			t.Errorf("%s\n got  kind=%s title=%q year=%d s=%d e=%d abs=%d end=%d\n want kind=%s title=%q year=%d s=%d e=%d abs=%d end=%d",
				c.path, got.Kind, got.Title, got.Year, got.Season, got.Episode, got.Absolute, got.EpisodeEnd,
				c.kind, c.title, c.year, c.season, c.ep, c.absolute, c.episodeEnd)
		}
	}
}

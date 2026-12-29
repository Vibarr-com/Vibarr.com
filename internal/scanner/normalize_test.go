package scanner

import "testing"

func TestNormalizeSeparatorsKeepsCodecAndChannelDots(t *testing.T) {
	for in, want := range map[string]string{
		"Movie.2019.1080p.BluRay.H.264.DTS.5.1":  "Movie 2019 1080p BluRay H.264 DTS 5.1",
		"Show.S01E02.h.265.DDP5.1.Atmos":         "Show S01E02 H.265 DDP5.1 Atmos",
		"Movie_2020_2160p_TrueHD_7.1":            "Movie 2020 2160p TrueHD 7.1",
		"1917.1080p.BluRay.x264":                 "1917 1080p BluRay x264",
		"Apollo.13.1995.720p":                    "Apollo 13 1995 720p",
		"Area.51.2015.1080p":                     "Area 51 2015 1080p",
		"Fahrenheit.451.2018.WEB":                "Fahrenheit 451 2018 WEB",
		"Show.S05.1080p":                         "Show S05 1080p",
		"The.Movie.2007.1.Extended.5.1.H.264-GP": "The Movie 2007 1 Extended 5.1 H.264-GP",
	} {
		if got := normalizeSeparators(in); got != want {
			t.Errorf("normalizeSeparators(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanTitleKeepsTheFirstCharacterOfAnyScript(t *testing.T) {
	for in, want := range map[string]string{
		"千と千尋の神隠し":       "千と千尋の神隠し",
		"기생충":            "기생충",
		"élite":          "Élite",
		"amélie poulain": "Amélie Poulain",
		"the matrix":     "The Matrix",
		"THE MATRIX":     "The Matrix",
		"WALL-E":         "Wall-e",
		"Mixed Case":     "Mixed Case",
	} {
		if got := cleanTitle(in); got != want {
			t.Errorf("cleanTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMovieTitlesThatContainQualityWords(t *testing.T) {
	type want struct {
		title string
		year  int
	}
	for name, w := range map[string]want{
		"The.Final.Cut.2004.720p.WEB.mkv":               {"The Final Cut", 2004},
		"Mr.Hollands.Opus.1995.1080p.BluRay.mkv":        {"Mr Hollands Opus", 1995},
		"Blade.Runner.The.Final.Cut.1982.2160p.mkv":     {"Blade Runner The Final Cut", 1982},
		"Movie.Remastered.1999.1080p.BluRay.mkv":        {"Movie", 1999},
		"Movie.2019.Extended.1080p.BluRay.mkv":          {"Movie", 2019},
		"Movie.2019.1080p.BluRay.H.264.DTS.5.1.mkv":     {"Movie", 2019},
		"Movie.1080p.BluRay.2019.mkv":                   {"Movie", 0},
		"Uncut.Gems.2019.1080p.mkv":                     {"Uncut Gems", 2019},
		"2001.A.Space.Odyssey.1968.1080p.mkv":           {"2001 A Space Odyssey", 1968},
		"Dune.2021.HDR.2160p.WEB-DL.mkv":                {"Dune", 2021},
		"The.Extended.Family.Plan.2023.720p.WEBRip.mkv": {"The Extended Family Plan", 2023},
	} {
		p := ParseFilename(name, 0)
		if p.Kind != KindMovie || p.Title != w.title || p.Year != w.year {
			t.Errorf("%s: kind=%s title=%q year=%d, want movie %q %d", name, p.Kind, p.Title, p.Year, w.title, w.year)
		}
	}
}

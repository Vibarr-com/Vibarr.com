package scanner_test

import (
	"testing"

	"github.com/vibarr/vibarr/internal/scanner"
)

func TestMovieFolderWithSeasonWordStaysMovie(t *testing.T) {
	cases := []struct {
		path, title string
		year        int
	}{
		{"Movies/Open Season (2006)/Open.Season.2006.1080p.BluRay.x264-GRP.mkv", "Open Season", 2006},
		{"Movies/Open Season 2 (2008)/Open.Season.2.2008.1080p.BluRay.x264-GRP.mkv", "Open Season 2", 2008},
		{"Open Season 3 (2010)/Open Season 3 1080p.mkv", "Open Season 3", 2010},
	}
	for _, c := range cases {
		p := scanner.ParseFilename(c.path, 0)
		if p.Kind != scanner.KindMovie || p.Title != c.title || p.Year != c.year {
			t.Errorf("%s: got kind=%v title=%q year=%d", c.path, p.Kind, p.Title, p.Year)
		}
	}
	if p := scanner.ParseFilename("TV/Fargo/Fargo.Season.2.1080p.mkv", 0); p.Kind != scanner.KindEpisode || p.Season != 2 || !p.IsSeasonPack {
		t.Errorf("season pack file: got %+v", p)
	}
}

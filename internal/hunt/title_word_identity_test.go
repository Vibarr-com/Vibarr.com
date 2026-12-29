package hunt

import (
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
)

func TestMovieTitleWithSeasonWordMatches(t *testing.T) {
	cases := []struct {
		release, title string
		year           int
		want           bool
	}{
		{"Open.Season.2006.1080p.BluRay.x264-GRP", "Open Season", 2006, true},
		{"Open.Season.2.2008.1080p.BluRay.x264-GRP", "Open Season 2", 2008, true},
		{"Open Season 3 2010 1080p BluRay x264-GRP", "Open Season 3", 2010, true},
		{"Open.Season.2.2008.1080p.BluRay.x264-GRP", "Open Season 3", 2010, false},
		{"Open.Season.2006.1080p.BluRay.x264-GRP", "Open Season", 2016, false},
		{"Open.Season.S01E02.1080p.WEB.x264-GRP", "Open Season", 2006, false},
		{"Fargo.Season.2.2015.1080p.BluRay.x264-GRP", "Fargo", 1996, false},
		{"Open.Season.2.1080p.BluRay.x264-GRP", "Open Season", 2006, false},
		{"Open.Season.2.2008.1080p.BluRay.x264-GRP", "Open Season", 2007, false},
	}
	for _, c := range cases {
		got, why := MatchIdentity(c.release, TargetIdentity{Kind: TargetMovieSlot, Title: c.title, Year: c.year})
		if got != c.want {
			t.Errorf("%q for %q (%d): got %v (%s), want %v", c.release, c.title, c.year, got, why, c.want)
		}
	}
}

func TestCountryTaggedSeriesDoNotCollide(t *testing.T) {
	cases := []struct {
		release, title string
		want           bool
	}{
		{"The.Office.UK.S01E01.1080p.WEB.x264-GRP", "The Office (US)", false},
		{"The.Office.US.S01E01.1080p.WEB.x264-GRP", "The Office (UK)", false},
		{"House.of.Cards.UK.S01E01.1080p.WEB.x264-GRP", "House of Cards (US)", false},
		{"The.Office.US.S01E01.1080p.WEB.x264-GRP", "The Office (US)", true},
		{"The.Office.S01E01.1080p.WEB.x264-GRP", "The Office (US)", true},
		{"Shameless.US.S01E01.1080p.WEB.x264-GRP", "Shameless", true},
	}
	for _, c := range cases {
		got, why := MatchIdentity(c.release, TargetIdentity{Kind: TargetEpisode, Title: c.title, Season: 1, Episode: 1})
		if got != c.want {
			t.Errorf("%q for %q: got %v (%s), want %v", c.release, c.title, got, why, c.want)
		}
	}
}

func TestOverlongReleaseTitleIsDropped(t *testing.T) {
	long := "Dune.2021.1080p.WEB-DL.x265-" + strings.Repeat("A", 4000)
	order := searchOrder(t, []indexers.SearchResult{
		{IndexerID: 2, IndexerName: "U1", Protocol: "newznab", Title: long, SizeGB: 2, Link: nzbLink("idx/long")},
		{IndexerID: 2, IndexerName: "U1", Protocol: "newznab", Title: "Dune.2021.1080p.WEB-DL.x265-BBB", SizeGB: 2, Link: nzbLink("idx/b")},
	})
	if len(order) != 1 || order[0] != "Dune.2021.1080p.WEB-DL.x265-BBB" {
		t.Fatalf("candidates = %d, want only the normal release", len(order))
	}
}

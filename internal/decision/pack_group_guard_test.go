package decision

import "testing"

func TestParseReleaseDoesNotTreatTrailingSeasonGroupAsSeasonPack(t *testing.T) {
	movie := Parse("Film.2019.1080p.WEB-DL.x264-S8", 0)
	if movie.SeasonPack {
		t.Fatalf("movie with trailing -S8 group must not be classified as SeasonPack: %+v", movie)
	}
	pack := Parse("Show.S08.1080p.WEB-DL.x264-GRP", 0)
	if !pack.SeasonPack {
		t.Fatalf("season pack S08 before tech tags must still be classified as SeasonPack: %+v", pack)
	}
}

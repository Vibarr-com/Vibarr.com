package hunt

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/tv"
)

// A season search lists packs only; it says how many single episodes of that season it left out,
// so "nothing found" is not read as "nothing exists".
func TestSearchSeasonCountsTheSingleEpisodesItLeftOut(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "The.Beverly.Hillbillies.S01E01.480p.WEB-DL.AAC2.0.H.264-GRP", SizeGB: 0.35, Link: nzbLink("idx/1")},
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "The.Beverly.Hillbillies.S01E02.480p.WEB-DL.AAC2.0.H.264-GRP", SizeGB: 0.35, Link: nzbLink("idx/2")},
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "The.Beverly.Hillbillies.S01E02.480p.WEB-DL.AAC2.0.H.264-GRP", SizeGB: 0.35, Link: nzbLink("idx/2b")},
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "The.Beverly.Hillbillies.S02E01.480p.WEB-DL.AAC2.0.H.264-GRP", SizeGB: 0.35, Link: nzbLink("idx/3")},
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "Petticoat.Junction.S01E01.480p.WEB-DL-GRP", SizeGB: 0.35, Link: nzbLink("idx/4")},
		},
	}
	_, _, tvSvc, _, h := newTestEnv(t, fs)
	ctx := context.Background()

	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title:   "The Beverly Hillbillies",
		Year:    1962,
		Seasons: []tv.SeasonSpec{{SeasonNumber: 1, EpisodeCount: 3}},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.SearchSeason(ctx, sr.ID, 1, "any")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Candidates) != 0 {
		t.Fatalf("season search listed %d candidates, want packs only", len(out.Candidates))
	}
	if out.SingleEpisodes != 2 {
		t.Fatalf("single episodes left out = %d, want 2 (S01E01 and S01E02, each once)", out.SingleEpisodes)
	}
}

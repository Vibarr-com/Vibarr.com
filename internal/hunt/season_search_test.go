package hunt

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestSearchSeasonReturnsOnlyMatchingSeasonPacksAndGrabMarksSeasonGrabbed(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "Chernobyl.S01E01.1080p.WEB-DL-GRP", SizeGB: 1.2, Link: nzbLink("idx/1")},
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "Chernobyl.S01.1080p.BluRay.x265-SiQ", SizeGB: 5.3, Link: nzbLink("idx/2")},
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "Chernobyl.S02.1080p.BluRay.x265-SiQ", SizeGB: 5.1, Link: nzbLink("idx/3")},
		},
	}
	dbm, _, tvSvc, dlSvc, h := newTestEnv(t, fs)
	ctx := context.Background()

	addHeldProvider(t, dlSvc, "Provider")

	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title:   "Chernobyl",
		Year:    2019,
		Seasons: []tv.SeasonSpec{{SeasonNumber: 1, EpisodeCount: 5}},
	})
	if err != nil {
		t.Fatal(err)
	}

	out, err := h.SearchSeason(ctx, sr.ID, 1, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchSeason: %v", err)
	}
	if len(out.Candidates) != 1 || out.Candidates[0].ReleaseTitle != "Chernobyl.S01.1080p.BluRay.x265-SiQ" {
		t.Fatalf("expected only Chernobyl S01 pack, got %+v", out.Candidates)
	}

	res, err := h.GrabSeason(ctx, sr.ID, 1, out.Candidates[0].ID, false)
	if err != nil {
		t.Fatalf("GrabSeason: %v", err)
	}
	if !res.Dispatch.Dispatched {
		t.Fatalf("expected season pack dispatched, got %+v", res.Dispatch)
	}
	var grabbedCount int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND season_number = 1 AND status = 'grabbed'", sr.ID).Scan(&grabbedCount); err != nil {
		t.Fatal(err)
	}
	if grabbedCount != 5 {
		t.Fatalf("expected all 5 season 1 episodes marked grabbed, got %d", grabbedCount)
	}
}

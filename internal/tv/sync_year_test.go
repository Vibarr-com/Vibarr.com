package tv_test

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestSyncFillsMissingYearOnly(t *testing.T) {
	_, svc := newTVTestDB(t)
	ctx := context.Background()
	src := &fakeSyncSource{
		resolveID: 87108,
		details: map[int64]*metadata.TVDetails{
			87108: {TMDBID: 87108, Name: "Chernobyl", Year: 2019, Seasons: []metadata.TVSeasonStub{{SeasonNumber: 1, EpisodeCount: 1}}},
		},
		seasons: map[string]*metadata.TVSeason{
			"s1": {SeasonNumber: 1, Episodes: []metadata.TVEpisode{{SeasonNumber: 1, EpisodeNumber: 1, Name: "1:23:45"}}},
		},
	}

	noYear, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "Chernobyl", InitialSeasons: 1, EpsPerSeason: 1})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	rep, err := svc.Sync(ctx, src, noYear.ID, tv.SyncOptions{})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	got, err := svc.GetSeries(ctx, noYear.ID)
	if err != nil {
		t.Fatalf("GetSeries: %v", err)
	}
	if got.Year != 2019 || !rep.YearUpdated {
		t.Fatalf("year = %d, year_updated = %v; want 2019, true", got.Year, rep.YearUpdated)
	}

	if err := svc.DeleteSeries(ctx, noYear.ID); err != nil {
		t.Fatalf("DeleteSeries: %v", err)
	}
	withYear, err := svc.AddSeries(ctx, tv.AddSeriesInput{Title: "Chernobyl", Year: 2018, InitialSeasons: 1, EpsPerSeason: 1})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	rep, err = svc.Sync(ctx, src, withYear.ID, tv.SyncOptions{})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	got, _ = svc.GetSeries(ctx, withYear.ID)
	if got.Year != 2018 || rep.YearUpdated {
		t.Fatalf("a year the user entered was changed: year = %d, year_updated = %v", got.Year, rep.YearUpdated)
	}
}

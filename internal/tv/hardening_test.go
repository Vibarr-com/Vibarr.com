package tv_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestSyncSeriesRematchReplacesPosterOverviewAndUnlockedEpisodeMetadata(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := tv.NewService(dbm)
	ctx := context.Background()
	sr, err := svc.AddSeries(ctx, tv.AddSeriesInput{
		Title:     "Wrong Show",
		Year:      2020,
		TMDBID:    100,
		PosterURL: "https://image.tmdb.org/t/p/w500/old_poster.jpg",
		Overview:  "Old mismatched overview",
		Seasons:   []tv.SeasonSpec{{SeasonNumber: 1, EpisodeCount: 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			"UPDATE episodes SET name = 'Old Episode One', overview = 'Old ep1 overview', meta_locked = 0 WHERE title_id = ? AND season_number = 1 AND episode_number = 1",
			sr.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"UPDATE episodes SET name = 'Locked Custom Name', overview = 'Locked overview', meta_locked = 1 WHERE title_id = ? AND season_number = 1 AND episode_number = 2",
			sr.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	src := &fakeSyncSource{
		details: map[int64]*metadata.TVDetails{
			200: {
				TMDBID:    200,
				Name:      "Right Show",
				PosterURL: "https://image.tmdb.org/t/p/w500/new_poster.jpg",
				Overview:  "Correct new overview",
				Seasons:   []metadata.TVSeasonStub{{SeasonNumber: 1, EpisodeCount: 2}},
			},
		},
		seasons: map[string]*metadata.TVSeason{
			"s1": {
				SeasonNumber: 1,
				Episodes: []metadata.TVEpisode{
					{SeasonNumber: 1, EpisodeNumber: 1, Name: "Correct Pilot", AirDate: "2024-01-01", Overview: "New ep1 overview"},
					{SeasonNumber: 1, EpisodeNumber: 2, Name: "Correct Second", AirDate: "2024-01-08", Overview: "New ep2 overview"},
				},
			},
		},
	}

	rep, err := svc.Sync(ctx, src, sr.ID, tv.SyncOptions{TMDBID: 200})
	if err != nil {
		t.Fatalf("SyncSeries rematch: %v", err)
	}
	if !rep.PosterUpdated || !rep.OverviewUpdated || rep.NamesUpdated != 1 || rep.SkippedLocked != 1 {
		t.Fatalf("unexpected rematch report: %+v", rep)
	}

	got, err := svc.GetSeries(ctx, sr.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.TMDBID != 200 || got.PosterURL != "https://image.tmdb.org/t/p/w500/new_poster.jpg" || got.Overview != "Correct new overview" {
		t.Fatalf("series metadata not replaced on rematch: %+v", got)
	}
	for _, ep := range got.Episodes {
		switch ep.EpisodeNumber {
		case 1:
			if ep.Name != "Correct Pilot" || ep.Overview != "New ep1 overview" {
				t.Fatalf("unlocked E01 not updated on rematch: %+v", ep)
			}
		case 2:
			if ep.Name != "Locked Custom Name" || ep.Overview != "Locked overview" {
				t.Fatalf("locked E02 must stay untouched on rematch: %+v", ep)
			}
		}
	}
}

func TestAddSeriesBatchNormalizesTitle(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := tv.NewService(dbm)
	// Decomposed NFD ("Cafe\u0301") must normalize to NFC ("Café") just like AddSeries.
	imp, skip, _, err := svc.ImportSeriesBatch(context.Background(), []tv.AddSeriesInput{
		{Title: "  Cafe\u0301  ", Year: 2022, Seasons: []tv.SeasonSpec{{SeasonNumber: 1, EpisodeCount: 1}}},
	})
	if err != nil || imp != 1 || skip != 0 {
		t.Fatalf("ImportSeriesBatch = (%d, %d, %v), want (1, 0, nil)", imp, skip, err)
	}
	list, err := svc.ListSeries(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("ListSeries: %v len=%d", err, len(list))
	}
	if list[0].Title != "Café" {
		t.Fatalf("stored batch title not NFC-normalized: got %q (% x), want %q", list[0].Title, list[0].Title, "Café")
	}
}

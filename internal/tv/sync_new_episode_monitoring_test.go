package tv

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/metadata"
)

// An episode that a later sync adds to a season follows that season: it is not
// monitored when no episode of the season is.
func TestSyncNewEpisodeFollowsItsSeasonMonitoring(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	svc := NewService(dbm)
	ts := "2026-01-01T00:00:00Z"
	var seriesID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('tv', 777, 'Running Show', 2025, ?, ?) RETURNING id`,
			ts, ts,
		).Scan(&seriesID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO episodes (title_id, season_number, episode_number, name, air_date, status, monitored, created_at, updated_at) VALUES
			 (?, 1, 1, 'Wanted 1', '2025-01-01', 'missing', 1, ?, ?),
			 (?, 1, 2, 'Wanted 2', '2025-01-08', 'missing', 0, ?, ?),
			 (?, 2, 1, 'Left out 1', '2026-01-01', 'missing', 0, ?, ?)`,
			seriesID, ts, ts, seriesID, ts, ts, seriesID, ts, ts,
		)
		return err
	}); err != nil {
		t.Fatalf("seed series: %v", err)
	}

	src := &stubTVSyncSource{
		detail: &metadata.TVDetails{
			TMDBID: 777,
			Name:   "Running Show",
			Seasons: []metadata.TVSeasonStub{
				{SeasonNumber: 1, EpisodeCount: 3},
				{SeasonNumber: 2, EpisodeCount: 2},
			},
		},
		seasons: map[int]*metadata.TVSeason{
			1: {SeasonNumber: 1, Episodes: []metadata.TVEpisode{
				{SeasonNumber: 1, EpisodeNumber: 1, Name: "Wanted 1", AirDate: "2025-01-01"},
				{SeasonNumber: 1, EpisodeNumber: 2, Name: "Wanted 2", AirDate: "2025-01-08"},
				{SeasonNumber: 1, EpisodeNumber: 3, Name: "Wanted 3", AirDate: "2025-01-15"},
			}},
			2: {SeasonNumber: 2, Episodes: []metadata.TVEpisode{
				{SeasonNumber: 2, EpisodeNumber: 1, Name: "Left out 1", AirDate: "2026-01-01"},
				{SeasonNumber: 2, EpisodeNumber: 2, Name: "Left out 2", AirDate: "2026-01-08"},
			}},
		},
	}
	rep, err := svc.Sync(ctx, src, seriesID, SyncOptions{})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if rep.EpisodesAdded != 2 {
		t.Fatalf("expected 2 new episodes, got %d", rep.EpisodesAdded)
	}

	monitored := func(se, ep int) int {
		t.Helper()
		var m int
		if err := dbm.Main.QueryRowContext(ctx,
			`SELECT monitored FROM episodes WHERE title_id = ? AND season_number = ? AND episode_number = ?`, seriesID, se, ep,
		).Scan(&m); err != nil {
			t.Fatalf("read S%02dE%02d: %v", se, ep, err)
		}
		return m
	}
	if got := monitored(2, 2); got != 0 {
		t.Errorf("new episode in a season with no monitored episode must not be monitored, got %d", got)
	}
	if got := monitored(1, 3); got != 1 {
		t.Errorf("new episode in a season that is being followed must be monitored, got %d", got)
	}
	if got := monitored(1, 2); got != 0 {
		t.Errorf("sync must not change an existing episode's monitoring, got %d", got)
	}
}

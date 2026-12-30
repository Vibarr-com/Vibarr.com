package tv

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/metadata"
)

type stubTVSyncSource struct {
	detail  *metadata.TVDetails
	seasons map[int]*metadata.TVSeason
}

func (s *stubTVSyncSource) TVDetails(context.Context, int64) (*metadata.TVDetails, error) {
	return s.detail, nil
}
func (s *stubTVSyncSource) TVSeason(_ context.Context, _ int64, se int) (*metadata.TVSeason, error) {
	if d, ok := s.seasons[se]; ok {
		return d, nil
	}
	return nil, errors.New("season fetch failed")
}
func (s *stubTVSyncSource) FindTVByTVDB(context.Context, int64) (int64, error)      { return 0, nil }
func (s *stubTVSyncSource) ResolveTVID(context.Context, string, int) (int64, error) { return 0, nil }

func TestSyncClearsRemovedAirDateAndSkipsAbsoluteNumbersOnPartialSync(t *testing.T) {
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
			`INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('tv', 555, 'Delayed Show', 2025, ?, ?) RETURNING id`,
			ts, ts,
		).Scan(&seriesID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO episodes (title_id, season_number, episode_number, name, air_date, status, meta_locked, created_at, updated_at) VALUES (?, 2, 1, 'Delayed Ep', '2026-06-01', 'missing', 0, ?, ?)`,
			seriesID, ts, ts,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO episodes (title_id, season_number, episode_number, name, air_date, status, meta_locked, created_at, updated_at) VALUES (?, 2, 2, 'Locked Ep', '2026-06-08', 'missing', 1, ?, ?)`,
			seriesID, ts, ts,
		)
		return err
	}); err != nil {
		t.Fatalf("seed series: %v", err)
	}

	src := &stubTVSyncSource{
		detail: &metadata.TVDetails{
			TMDBID: 555,
			Name:   "Delayed Show",
			Seasons: []metadata.TVSeasonStub{
				{SeasonNumber: 1, EpisodeCount: 10}, // fails to fetch -> partial sync!
				{SeasonNumber: 2, EpisodeCount: 3},
			},
		},
		seasons: map[int]*metadata.TVSeason{
			2: {
				SeasonNumber: 2,
				Episodes: []metadata.TVEpisode{
					{SeasonNumber: 2, EpisodeNumber: 1, Name: "Delayed Ep", AirDate: ""},
					{SeasonNumber: 2, EpisodeNumber: 2, Name: "Locked Ep", AirDate: ""},
					{SeasonNumber: 2, EpisodeNumber: 3, Name: "New S2E3", AirDate: "2026-07-01"},
				},
			},
		},
	}

	rep, err := svc.Sync(ctx, src, seriesID, SyncOptions{})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if !rep.Partial {
		t.Fatalf("expected Partial=true when season 1 failed")
	}

	var unlockedAir, lockedAir string
	var s2e3Abs int
	if err := dbm.Main.QueryRowContext(ctx, `SELECT air_date FROM episodes WHERE title_id=? AND season_number=2 AND episode_number=1`, seriesID).Scan(&unlockedAir); err != nil {
		t.Fatal(err)
	}
	if unlockedAir != "" {
		t.Fatalf("unlocked episode air_date should be cleared when source removes it, got %q", unlockedAir)
	}
	if err := dbm.Main.QueryRowContext(ctx, `SELECT air_date FROM episodes WHERE title_id=? AND season_number=2 AND episode_number=2`, seriesID).Scan(&lockedAir); err != nil {
		t.Fatal(err)
	}
	if lockedAir != "2026-06-08" {
		t.Fatalf("meta_locked episode air_date should be preserved, got %q", lockedAir)
	}
	if err := dbm.Main.QueryRowContext(ctx, `SELECT absolute_number FROM episodes WHERE title_id=? AND season_number=2 AND episode_number=3`, seriesID).Scan(&s2e3Abs); err != nil {
		t.Fatal(err)
	}
	if s2e3Abs != 0 {
		t.Fatalf("partial sync must not assign bogus absolute_number to S02E03, got %d", s2e3Abs)
	}
}

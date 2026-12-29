package tv_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/tv"
)

type mapSyncSource struct {
	details *metadata.TVDetails
	seasons map[int]*metadata.TVSeason
	fetched []int
}

func (m *mapSyncSource) TVDetails(ctx context.Context, id int64) (*metadata.TVDetails, error) {
	return m.details, nil
}
func (m *mapSyncSource) TVSeason(ctx context.Context, id int64, season int) (*metadata.TVSeason, error) {
	m.fetched = append(m.fetched, season)
	if se, ok := m.seasons[season]; ok {
		return se, nil
	}
	return nil, metadata.ErrTMDBNotFound
}
func (m *mapSyncSource) FindTVByTVDB(ctx context.Context, tvdbID int64) (int64, error) {
	return 0, metadata.ErrTMDBNotFound
}
func (m *mapSyncSource) ResolveTVID(ctx context.Context, title string, year int) (int64, error) {
	return 0, metadata.ErrTMDBNotFound
}

func TestSyncKeepsLatestSeasonsUpdatesYearPlaceholdersAndProtectsImporting(t *testing.T) {
	dbm, svc := newTVTestDB(t)
	ctx := context.Background()

	// Seed a year-numbered show with Season 2024 placeholder "S2024E01" plus phantom E02 that is currently 'importing'.
	sr, err := svc.AddSeries(ctx, tv.AddSeriesInput{
		TMDBID:  88001,
		Title:   "Frontline News",
		Year:    1996,
		Seasons: []tv.SeasonSpec{{SeasonNumber: 2024, EpisodeCount: 2}},
	})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE episodes SET name = 'S2024E01' WHERE id = ?", sr.Episodes[0].ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO downloads (title_id, episode_id, release_title, protocol, state, created_at, updated_at) VALUES (?, ?, 'Frontline.S2024E02', 'usenet', 'importing', '2026-01-01', '2026-01-01')",
			sr.ID, sr.Episodes[1].ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Build 5 seasons (0, 1996, 2023, 2024, 2025) and sync with MaxSeasons=3 -> must keep latest seasons (2023, 2024, 2025).
	stubs := []metadata.TVSeasonStub{
		{SeasonNumber: 0, EpisodeCount: 1, Name: "Specials"},
		{SeasonNumber: 1996, EpisodeCount: 1, Name: "Season 1996"},
		{SeasonNumber: 2023, EpisodeCount: 1, Name: "Season 2023"},
		{SeasonNumber: 2024, EpisodeCount: 1, Name: "Season 2024"},
		{SeasonNumber: 2025, EpisodeCount: 1, Name: "Season 2025"},
	}
	seasons := map[int]*metadata.TVSeason{}
	for _, st := range stubs {
		seasons[st.SeasonNumber] = &metadata.TVSeason{
			SeasonNumber: st.SeasonNumber,
			Name:         st.Name,
			Episodes: []metadata.TVEpisode{
				{SeasonNumber: st.SeasonNumber, EpisodeNumber: 1, Name: fmt.Sprintf("Real %d Ep 1", st.SeasonNumber), AirDate: "2024-01-15"},
			},
		}
	}
	src := &mapSyncSource{
		details: &metadata.TVDetails{TMDBID: 88001, Name: "Frontline News", Seasons: stubs},
		seasons: seasons,
	}

	rep, err := svc.Sync(ctx, src, sr.ID, tv.SyncOptions{MaxSeasons: 3})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if len(src.fetched) != 3 || src.fetched[0] != 2023 || src.fetched[1] != 2024 || src.fetched[2] != 2025 {
		t.Fatalf("expected latest 3 seasons [2023 2024 2025] fetched, got %v", src.fetched)
	}
	if rep.NamesUpdated != 1 {
		t.Fatalf("expected 4-digit placeholder S2024E01 updated, got NamesUpdated=%d", rep.NamesUpdated)
	}
	if rep.Pruned != 0 || rep.SkippedProtected != 1 {
		t.Fatalf("expected phantom E02 with state='importing' protected from pruning, got %+v", rep)
	}

	gotSr, err := svc.GetSeries(ctx, sr.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundUpdated := false
	for _, ep := range gotSr.Episodes {
		if ep.SeasonNumber == 2024 && ep.EpisodeNumber == 1 && ep.Name == "Real 2024 Ep 1" {
			foundUpdated = true
		}
	}
	if !foundUpdated {
		t.Fatalf("expected S2024E01 renamed to 'Real 2024 Ep 1', got %+v", gotSr.Episodes)
	}

	// With IncludeSpecials=true and MaxSeasons=3 -> must keep [0, 2024, 2025].
	src.fetched = nil
	if _, err := svc.Sync(ctx, src, sr.ID, tv.SyncOptions{IncludeSpecials: true, MaxSeasons: 3}); err != nil {
		t.Fatalf("Sync IncludeSpecials: %v", err)
	}
	if len(src.fetched) != 3 || src.fetched[0] != 0 || src.fetched[1] != 2024 || src.fetched[2] != 2025 {
		t.Fatalf("expected [0 2024 2025] when IncludeSpecials=true & MaxSeasons=3, got %v", src.fetched)
	}
}

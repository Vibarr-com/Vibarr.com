package calendar

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestRangeReportsSkippedEpisodesAsUnmonitored(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	calSvc := NewService(dbm)
	calSvc.SetClock(func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) })

	sr, err := tv.NewService(dbm).AddSeries(ctx, tv.AddSeriesInput{Title: "Partly Wanted", Year: 2024, InitialSeasons: 1, EpsPerSeason: 2})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	wanted, skipped := sr.Episodes[0].ID, sr.Episodes[1].ID
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE episodes SET air_date = '2026-12-10' WHERE id IN (?, ?)", wanted, skipped); err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE episodes SET monitored = 0 WHERE id = ?", skipped); err != nil {
		t.Fatal(err)
	}

	rng, err := calSvc.Range(ctx, "2026-12-01", "2026-12-31", KindEpisode, nil)
	if err != nil {
		t.Fatalf("Range: %v", err)
	}
	if len(rng.Items) != 2 {
		t.Fatalf("got %d items, want 2: %+v", len(rng.Items), rng.Items)
	}
	for _, it := range rng.Items {
		want := it.EpisodeID == wanted
		if it.Monitored != want {
			t.Errorf("episode %d monitored = %v, want %v", it.EpisodeID, it.Monitored, want)
		}
	}
}

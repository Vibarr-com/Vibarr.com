package tv_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestSeriesEpisodesReportUnmonitored(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	ctx := context.Background()
	res, err := dbm.Main.ExecContext(ctx, "INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('tv', 77, 'Partly Wanted', 2021, 'now', 'now')")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	for ep := 1; ep <= 3; ep++ {
		monitored := 1
		if ep == 2 {
			monitored = 0
		}
		if _, err := dbm.Main.ExecContext(ctx, "INSERT INTO episodes (title_id, season_number, episode_number, name, status, monitored, created_at, updated_at) VALUES (?, 1, ?, 'Ep', 'missing', ?, 'now', 'now')", id, ep, monitored); err != nil {
			t.Fatal(err)
		}
	}
	svc := tv.NewService(dbm)

	check := func(where string, eps []tv.Episode) {
		t.Helper()
		if len(eps) != 3 {
			t.Fatalf("%s: got %d episodes, want 3", where, len(eps))
		}
		for _, ep := range eps {
			want := ep.EpisodeNumber == 2
			if ep.Unmonitored != want {
				t.Errorf("%s: episode %d unmonitored = %v, want %v", where, ep.EpisodeNumber, ep.Unmonitored, want)
			}
		}
	}

	sr, err := svc.GetSeries(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	check("GetSeries", sr.Episodes)

	list, err := svc.ListSeries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("ListSeries: got %d series, want 1", len(list))
	}
	check("ListSeries", list[0].Episodes)

	if sr.SkippedCount != 1 {
		t.Errorf("GetSeries: skipped count = %d, want 1", sr.SkippedCount)
	}
	sums, err := svc.ListSeriesSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 1 || len(sums[0].Seasons) != 1 {
		t.Fatalf("ListSeriesSummary: got %+v", sums)
	}
	if sums[0].SkippedCount != 1 || sums[0].Seasons[0].Skipped != 1 {
		t.Errorf("ListSeriesSummary: skipped = %d (season %d), want 1", sums[0].SkippedCount, sums[0].Seasons[0].Skipped)
	}
}

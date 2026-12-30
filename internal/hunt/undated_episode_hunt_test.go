package hunt

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/tv"
)

// With the air-date guard on, the scheduled hunt leaves the undated episodes of a synced series
// alone, as the request hunt does. A series without any dates is still hunted.
func TestScheduledHuntSkipsUnannouncedEpisodes(t *testing.T) {
	dbm, _, tvSvc, _, h := newTestEnv(t, &fakeSearcher{})
	ctx := context.Background()
	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Renewed Show", Year: 2024, Seasons: []tv.SeasonSpec{{SeasonNumber: 1, EpisodeCount: 2}, {SeasonNumber: 2, EpisodeCount: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	aired := time.Now().UTC().AddDate(0, 0, -30).Format("2006-01-02")
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE titles SET meta_synced_at = ? WHERE id = ?", now, sr.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE episodes SET air_date = ?, status = 'available', file_path = 'TV/s1e' || id || '.mkv', measured_quality = '{\"resolution\":\"1080p\",\"source\":\"web-dl\"}' WHERE title_id = ? AND season_number = 1", aired, sr.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET air_date = '' WHERE title_id = ? AND season_number = 2", sr.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	hunt := func() AutoHuntReport {
		t.Helper()
		runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		rep, err := h.AutoHunt(runCtx, AutoHuntOptions{DryRun: true, MaxItems: 5})
		if err != nil {
			t.Fatalf("AutoHunt: %v", err)
		}
		return rep
	}
	rep := hunt()
	if !rep.AirDateGuard {
		t.Fatalf("air-date guard expected on by default")
	}
	if len(rep.Items) > 0 {
		t.Fatalf("air-date guard is on, yet %d undated episode(s) were searched, first: %+v", len(rep.Items), rep.Items[0])
	}

	manual, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Hand Made Show", Year: 2024, InitialSeasons: 1, EpsPerSeason: 2})
	if err != nil {
		t.Fatal(err)
	}
	rep = hunt()
	if len(rep.Items) != 2 {
		t.Fatalf("undated episodes of a series without dates must still be hunted; got %d items: %+v", len(rep.Items), rep.Items)
	}
	for _, item := range rep.Items {
		if item.TitleID != manual.ID {
			t.Fatalf("unexpected hunt item: %+v", item)
		}
	}
}

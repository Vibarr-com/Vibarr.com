package scheduler

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

// A schedule that repeats every N hours keeps its planned time: edits that leave the
// interval alone, a time zone change and the length of a run must not move it.
func TestIntervalScheduleKeepsItsPlannedTime(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	var clock, finishAt atomic.Int64
	at := func(day, hour, minute, sec int) int64 {
		return time.Date(2026, 12, day, hour, minute, sec, 0, time.UTC).UnixNano()
	}
	clock.Store(at(13, 12, 0, 0))
	eng := New(dbm, nil, time.UTC)
	eng.SetClock(func() time.Time { return time.Unix(0, clock.Load()).UTC() })
	if err := eng.SeedDefaults(ctx); err != nil {
		t.Fatalf("SeedDefaults: %v", err)
	}
	list, err := eng.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var id int64
	for _, sc := range list {
		if sc.Task == "verified_backup" {
			id = sc.ID
		}
	}
	next := func(step string) string {
		t.Helper()
		sc, err := eng.Get(ctx, id)
		if err != nil {
			t.Fatalf("%s: Get: %v", step, err)
		}
		return sc.NextRunAt
	}
	const planned = "2026-12-14T03:30:00Z"
	if got := next("seed"); got != planned {
		t.Fatalf("seeded next run = %s, want %s", got, planned)
	}

	if _, err := eng.Update(ctx, id, UpdateInput{Payload: map[string]any{"keep_last": 10, "interval_hours": 24}}); err != nil {
		t.Fatalf("Update keep_last: %v", err)
	}
	if got := next("same interval saved"); got != planned {
		t.Errorf("saving the same interval moved the next run to %s, want %s", got, planned)
	}
	off, on := false, true
	if _, err := eng.Update(ctx, id, UpdateInput{Enabled: &off}); err != nil {
		t.Fatalf("Update off: %v", err)
	}
	if _, err := eng.Update(ctx, id, UpdateInput{Enabled: &on}); err != nil {
		t.Fatalf("Update on: %v", err)
	}
	if got := next("switched off and on"); got != planned {
		t.Errorf("switching the schedule off and on moved the next run to %s, want %s", got, planned)
	}

	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	eng.SetLocation(loc)
	if err := eng.RecomputeCalendarSchedules(ctx); err != nil {
		t.Fatalf("RecomputeCalendarSchedules: %v", err)
	}
	if got := next("time zone changed"); got != planned {
		t.Errorf("a time zone change moved the next run to %s, want %s", got, planned)
	}

	eng.Register("verified_backup", func(context.Context, map[string]any) (string, bool, error) {
		clock.Store(finishAt.Load())
		return "ok", false, nil
	}, time.Minute)

	// The run starts a little late and takes seven minutes.
	clock.Store(at(14, 3, 31, 10))
	finishAt.Store(at(14, 3, 38, 10))
	if n := eng.Tick(ctx); n != 1 {
		t.Fatalf("expected the backup to start, started %d", n)
	}
	eng.Wait()
	if got, want := next("after a run"), "2026-12-15T03:30:00Z"; got != want {
		t.Errorf("next run after a run = %s, want %s", got, want)
	}

	// After days of downtime the run is made up once and the planned time of day is kept.
	clock.Store(at(18, 14, 0, 0))
	finishAt.Store(at(18, 14, 5, 0))
	if n := eng.Tick(ctx); n != 1 {
		t.Fatalf("expected the missed backup to start, started %d", n)
	}
	eng.Wait()
	if got, want := next("after downtime"), "2026-12-19T03:30:00Z"; got != want {
		t.Errorf("next run after downtime = %s, want %s", got, want)
	}
}

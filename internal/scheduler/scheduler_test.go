package scheduler_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/scheduler"
)

func TestSeedIdempotentDueTickNoOverlapPanicAndDST(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	bus := events.NewBus(dbm)
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	eng := scheduler.New(dbm, bus, time.UTC)
	eng.SetClock(func() time.Time { return now })

	// 1. Seed twice -> 6 rows, owner edit survives re-seed
	if err := eng.SeedDefaults(ctx); err != nil {
		t.Fatalf("SeedDefaults 1: %v", err)
	}
	list, _ := eng.List(ctx)
	if len(list) != 6 {
		t.Fatalf("expected 6 seeded schedules, got %d", len(list))
	}
	var mh *scheduler.Schedule
	for i := range list {
		if list[i].Task == "missing_hunt" {
			mh = &list[i]
		}
	}
	if mh == nil || mh.Enabled || mh.Preset != "hourly" || mh.Payload["dry_run"] != true {
		t.Fatalf("expected missing_hunt disabled+hourly+dry_run=true, got %+v", mh)
	}
	p15 := "every_15m"
	if _, err := eng.Update(ctx, list[0].ID, scheduler.UpdateInput{Preset: &p15}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if err := eng.SeedDefaults(ctx); err != nil {
		t.Fatalf("SeedDefaults 2: %v", err)
	}
	after, _ := eng.Get(ctx, list[0].ID)
	if after.Preset != "every_15m" {
		t.Fatalf("re-seed overwrote owner edit: got %q", after.Preset)
	}

	// 2. Register blocking runner on disk_sweep -> no overlap on concurrent Tick + RunNow
	gate := make(chan struct{})
	var runs atomic.Int32
	eng.Register("disk_sweep", func(ctx context.Context, payload map[string]any) (string, bool, error) {
		runs.Add(1)
		<-gate
		return "checked ok", false, nil
	}, time.Minute)
	eng.Register("swaparr_sweep", func(ctx context.Context, payload map[string]any) (string, bool, error) {
		panic("boom test")
	}, time.Minute)

	// Advance clock 20 minutes -> disk_sweep and swaparr_sweep are due
	now = now.Add(20 * time.Minute)
	started := eng.Tick(ctx)
	if started != 2 {
		t.Fatalf("expected 2 due tasks started, got %d", started)
	}
	// Second Tick and RunNow while disk_sweep is still blocked MUST NOT overlap
	if s2 := eng.Tick(ctx); s2 != 0 {
		t.Fatalf("expected 0 started during inflight overlap, got %d", s2)
	}
	if err := eng.RunNow(ctx, list[0].ID); !errors.Is(err, scheduler.ErrAlreadyRunning) {
		t.Fatalf("expected ErrAlreadyRunning, got %v", err)
	}
	close(gate)
	eng.Wait()

	if runs.Load() != 1 {
		t.Fatalf("expected exactly 1 execution of disk_sweep, got %d", runs.Load())
	}
	dAfter, _ := eng.Get(ctx, list[0].ID)
	if dAfter.LastStatus != "ok" || dAfter.LastSummary != "checked ok" || dAfter.RunningUntil != "" {
		t.Fatalf("unexpected disk_sweep state: %+v", dAfter)
	}
	// Panic in swaparr_sweep recovered cleanly into last_status=error
	swAfter, _ := eng.Get(ctx, list[1].ID)
	if swAfter.LastStatus != "error" || swAfter.RunningUntil != "" {
		t.Fatalf("expected recovered panic status=error, got %+v", swAfter)
	}

	// 3. DST-safe NextRun across US spring-forward (2026-03-08 02:00 -> 03:00 in America/New_York)
	ny, err := time.LoadLocation("America/New_York")
	if err == nil {
		beforeDST := time.Date(2026, 3, 7, 12, 0, 0, 0, ny)
		nxt := scheduler.NextRun("daily", 3, 30, 0, beforeDST, ny).In(ny)
		if nxt.Hour() != 3 || nxt.Minute() != 30 || nxt.Day() != 8 {
			t.Fatalf("expected 2026-03-08 03:30 NY across DST, got %v", nxt)
		}
	}
}

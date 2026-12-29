package scheduler

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
)

func TestHealFutureTimestampsPreservesLongBackupIntervals(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	eng := New(dbm, events.NewBus(dbm), time.UTC)
	if err := eng.SeedDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := eng.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var backupID int64
	for _, sc := range list {
		if sc.Task == "verified_backup" {
			backupID = sc.ID
			break
		}
	}
	if backupID == 0 {
		t.Fatalf("verified_backup schedule not found")
	}
	updated, err := eng.Update(ctx, backupID, UpdateInput{
		Payload: map[string]any{"keep_last": 7, "interval_hours": 672}, // 28 days
	})
	if err != nil {
		t.Fatalf("Update 28d backup interval: %v", err)
	}

	if healed := eng.HealFutureTimestamps(ctx); healed != 0 {
		t.Fatalf("expected 0 healed for valid 28-day backup interval, got %d", healed)
	}
	after, err := eng.Get(ctx, backupID)
	if err != nil {
		t.Fatal(err)
	}
	if after.NextRunAt != updated.NextRunAt {
		t.Fatalf("valid 28-day next_run_at was overwritten: before=%s after=%s", updated.NextRunAt, after.NextRunAt)
	}
}

func TestRunNowRefusesStartAfterBaseContextCancelled(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	eng := New(dbm, events.NewBus(dbm), time.UTC)
	baseCtx, cancel := context.WithCancel(ctx)
	eng.SetBaseContext(baseCtx)
	if err := eng.SeedDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	eng.Register("disk_sweep", func(ctx context.Context, payload map[string]any) (string, bool, error) {
		return "ok", false, nil
	}, time.Minute)
	list, err := eng.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := eng.RunNow(ctx, list[0].ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled when base context is cancelled, got %v", err)
	}
}

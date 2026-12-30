package scheduler

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
)

func TestHealFutureTimestampsRepairsSkewedSchedules(t *testing.T) {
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
	now := time.Now().UTC()
	farFuture := now.Add(365 * 24 * time.Hour).Format(time.RFC3339)
	stuckLease := now.Add(48 * time.Hour).Format(time.RFC3339)

	// Corrupt one enabled schedule with far-future next_run_at and stuck running_until.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE schedules SET enabled = 1, next_run_at = ?, running_until = ? WHERE id = (SELECT MIN(id) FROM schedules)", farFuture, stuckLease)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	healed := eng.HealFutureTimestamps(ctx)
	if healed != 1 {
		t.Fatalf("healed = %d, want 1", healed)
	}
	var gotNext, gotLease string
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT next_run_at, running_until FROM schedules WHERE id = (SELECT MIN(id) FROM schedules)").Scan(&gotNext, &gotLease); err != nil {
		t.Fatal(err)
	}
	if gotNext >= now.Add(14*24*time.Hour).Format(time.RFC3339) {
		t.Fatalf("next_run_at was not repaired: %s", gotNext)
	}
	if gotLease != "" {
		t.Fatalf("stuck running_until was not cleared: %q", gotLease)
	}
	// Steady-state second call should heal 0 rows.
	if again := eng.HealFutureTimestamps(ctx); again != 0 {
		t.Fatalf("second heal = %d, want 0", again)
	}
}

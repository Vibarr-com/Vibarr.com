package worker

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/jobs"
)

func openMaintenanceEngine(t *testing.T) (*Engine, *db.Manager) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	old := time.Now().UTC().Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano)
	if _, err := dbm.Main.Exec("INSERT INTO jobs (kind, state, run_after, created_at, updated_at) VALUES ('x', 'completed', ?, ?, ?)", old, old, old); err != nil {
		t.Fatal(err)
	}
	return NewEngine(dbm, jobs.NewQueue(dbm), nil, nil, nil, nil, dir), dbm
}

func oldJobCount(t *testing.T, dbm *db.Manager) int {
	t.Helper()
	var n int
	if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM jobs WHERE kind = 'x'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func setStoredMaintenance(t *testing.T, dbm *db.Manager, at time.Time) {
	t.Helper()
	if _, err := dbm.Main.Exec("INSERT OR REPLACE INTO schema_meta (key, value) VALUES ('last_maintenance_unix', ?)", at.Unix()); err != nil {
		t.Fatal(err)
	}
}

func TestOverdueCleanUpRunsSoonAfterStart(t *testing.T) {
	prev := maintenanceStartDelay
	maintenanceStartDelay = 0
	t.Cleanup(func() { maintenanceStartDelay = prev })

	e, dbm := openMaintenanceEngine(t)
	setStoredMaintenance(t, dbm, time.Now().Add(-7*time.Hour))
	e.RunDiskSweep(context.Background())
	if n := oldJobCount(t, dbm); n != 0 {
		t.Fatalf("old finished job still stored after an overdue clean-up: %d", n)
	}
	last, ok := dbm.LastMaintenance(context.Background())
	if !ok || time.Since(last) > time.Minute {
		t.Fatalf("clean-up time not stored: %v %v", last, ok)
	}
}

func TestCleanUpRunsOnFirstStartWithoutStoredTime(t *testing.T) {
	prev := maintenanceStartDelay
	maintenanceStartDelay = 0
	t.Cleanup(func() { maintenanceStartDelay = prev })

	e, dbm := openMaintenanceEngine(t)
	e.RunDiskSweep(context.Background())
	if n := oldJobCount(t, dbm); n != 0 {
		t.Fatalf("clean-up did not run when no time was stored: %d", n)
	}
}

func TestRecentCleanUpIsNotRepeatedAfterRestart(t *testing.T) {
	prev := maintenanceStartDelay
	maintenanceStartDelay = 0
	t.Cleanup(func() { maintenanceStartDelay = prev })

	e, dbm := openMaintenanceEngine(t)
	setStoredMaintenance(t, dbm, time.Now().Add(-time.Hour))
	e.RunDiskSweep(context.Background())
	if n := oldJobCount(t, dbm); n != 1 {
		t.Fatalf("clean-up ran again one hour after the last one: %d", n)
	}
}

func TestOverdueCleanUpWaitsForTheStartDelay(t *testing.T) {
	e, dbm := openMaintenanceEngine(t)
	setStoredMaintenance(t, dbm, time.Now().Add(-7*time.Hour))
	e.RunDiskSweep(context.Background())
	if n := oldJobCount(t, dbm); n != 1 {
		t.Fatalf("clean-up ran during start-up: %d", n)
	}
}

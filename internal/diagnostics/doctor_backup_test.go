package diagnostics_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
)

func scheduledBackupCheck(t *testing.T, dbm *db.Manager, dir string) diagnostics.CheckResult {
	t.Helper()
	for _, c := range diagnostics.RunDoctor(context.Background(), dbm, dir, 1.0).Checks {
		if c.Name == "Scheduled Backup" {
			return c
		}
	}
	t.Fatal("doctor report has no Scheduled Backup check")
	return diagnostics.CheckResult{}
}

// The health report must say so when the last scheduled backup failed or was skipped, instead of leaving
// it to be discovered when a backup is needed.
func TestDoctorReportsFailedAndSkippedScheduledBackups(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()

	if c := scheduledBackupCheck(t, dbm, dir); c.Status != "ok" {
		t.Fatalf("no backup schedule yet should not be a problem: %+v", c)
	}

	if _, err := dbm.Main.ExecContext(ctx,
		`INSERT INTO schedules (task, enabled, preset, last_run_at, last_status, last_error, last_summary, next_run_at, created_at, updated_at)
		 VALUES ('verified_backup', 1, 'daily', '2026-06-01T03:30:00Z', 'error', 'vacuum into: disk I/O error', '', '2026-06-02T03:30:00Z', '2026-01-01T00:00:00Z', '2026-06-01T03:30:00Z')`); err != nil {
		t.Fatal(err)
	}
	c := scheduledBackupCheck(t, dbm, dir)
	if c.Status != "error" || !strings.Contains(c.Detail, "disk I/O error") || !strings.Contains(c.Detail, "2026-06-01") {
		t.Fatalf("failed backup must be an error naming the cause and time: %+v", c)
	}

	if _, err := dbm.Main.ExecContext(ctx,
		"UPDATE schedules SET last_status = 'skipped', last_error = '', last_summary = 'skipped: low disk safety brake active' WHERE task = 'verified_backup'"); err != nil {
		t.Fatal(err)
	}
	c = scheduledBackupCheck(t, dbm, dir)
	if c.Status != "warn" || !strings.Contains(c.Detail, "low disk") {
		t.Fatalf("skipped backup must be a warning giving the reason: %+v", c)
	}

	if _, err := dbm.Main.ExecContext(ctx,
		"UPDATE schedules SET last_status = 'ok', last_summary = 'created vibarr_auto_x.db (12 KB)' WHERE task = 'verified_backup'"); err != nil {
		t.Fatal(err)
	}
	if c = scheduledBackupCheck(t, dbm, dir); c.Status != "ok" {
		t.Fatalf("successful backup should be ok: %+v", c)
	}

	if _, err := dbm.Main.ExecContext(ctx, "UPDATE schedules SET enabled = 0 WHERE task = 'verified_backup'"); err != nil {
		t.Fatal(err)
	}
	if c = scheduledBackupCheck(t, dbm, dir); c.Status != "warn" || !strings.Contains(strings.ToLower(c.Detail), "turned off") {
		t.Fatalf("a disabled backup schedule should be a warning: %+v", c)
	}
}

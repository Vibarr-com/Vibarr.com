package worker_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/scheduler"
	"github.com/vibarr/vibarr/internal/worker"
)

// Backups are written to the settings drive, so only that drive running low may hold them back.
func TestScheduledBackupDependsOnlyOnTheSettingsDrive(t *testing.T) {
	cases := []struct {
		name, floorGB, status string
		files                 int
	}{
		{"the media drive is full", "0.001", "ok", 1},
		{"the settings drive is full", "100000", "skipped", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ctx := context.Background()
			dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer dbm.Close()
			if _, err := dbm.Main.Exec(
				"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'disk_floor_gb', ?, ?)",
				tc.floorGB, time.Now().UTC().Format(time.RFC3339)); err != nil {
				t.Fatal(err)
			}
			bus := events.NewBus(dbm)
			sched := scheduler.New(dbm, bus, time.UTC)
			if err := sched.SeedDefaults(ctx); err != nil {
				t.Fatal(err)
			}
			eng := worker.NewEngine(dbm, jobs.NewQueue(dbm), bus, nil, nil, nil, dir)
			eng.SetScheduler(sched, cleanup.NewService(dbm))
			eng.SetDiskStatusForTest(true, 2)

			var id int64
			if err := dbm.Main.QueryRow("SELECT id FROM schedules WHERE task = 'verified_backup'").Scan(&id); err != nil {
				t.Fatal(err)
			}
			if err := sched.RunNow(ctx, id); err != nil {
				t.Fatal(err)
			}
			sched.Wait()
			sc, err := sched.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			files, _ := filepath.Glob(filepath.Join(dir, "backups", "vibarr_auto_*.db"))
			if sc.LastStatus != tc.status || len(files) != tc.files {
				t.Errorf("status=%q summary=%q error=%q, %d backup file(s); want %q and %d",
					sc.LastStatus, sc.LastSummary, sc.LastError, len(files), tc.status, tc.files)
			}
		})
	}
}

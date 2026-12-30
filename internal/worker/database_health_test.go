package worker_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/scheduler"
	"github.com/vibarr/vibarr/internal/worker"
)

func eventsOfType(t *testing.T, dbm *db.Manager, eventType string) []string {
	t.Helper()
	rows, err := dbm.Activity.QueryContext(context.Background(), "SELECT level || ' ' || data_json FROM events WHERE type = ? ORDER BY id", eventType)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// A database file damaged while the server runs must raise an error-level event, not wait to be found at
// the next restart.
func TestCheckDatabaseIntegrityRaisesAnErrorEventForADamagedFile(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	dbm, err := db.Open(mainPath, filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	bus := events.NewBus(dbm)
	eng := worker.NewEngine(dbm, jobs.NewQueue(dbm), bus, nil, nil, nil, dir)

	if rep := eng.CheckDatabaseIntegrity(ctx); !rep.OK() {
		t.Fatalf("healthy databases reported damaged: %+v", rep)
	}
	if got := eventsOfType(t, dbm, "system.db_integrity_failed"); len(got) != 0 {
		t.Fatalf("event raised for healthy databases: %v", got)
	}

	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for i := 0; i < 2000; i++ {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO titles (media_type, tmdb_id, title, year, overview, created_at, updated_at) VALUES ('movie', ?, ?, 2016, ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')",
				i+1, fmt.Sprintf("Title %d", i), strings.Repeat("o", 400)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(mainPath, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte(strings.Repeat("\xA5", 64*1024)), fi.Size()/2); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	if rep := eng.CheckDatabaseIntegrity(ctx); rep.MainProblem == "" {
		t.Fatal("damaged main database not reported")
	}
	got := eventsOfType(t, dbm, "system.db_integrity_failed")
	if len(got) != 1 || !strings.HasPrefix(got[0], "error ") || !strings.Contains(got[0], "vibarr.db") {
		t.Fatalf("want one error-level event naming vibarr.db, got %v", got)
	}
}

// A scheduled backup that cannot be written must raise an error-level event; the schedule row alone is
// only seen by someone who opens the schedule list.
func TestScheduledBackupFailureRaisesAnErrorEvent(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	bus := events.NewBus(dbm)
	sched := scheduler.New(dbm, bus, time.UTC)
	if err := sched.SeedDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	eng := worker.NewEngine(dbm, jobs.NewQueue(dbm), bus, nil, nil, nil, dir)
	eng.SetScheduler(sched, nil)

	// A regular file where the backups folder should be makes every snapshot fail.
	if err := os.WriteFile(filepath.Join(dir, "backups"), []byte("not a folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	list, _ := sched.List(ctx)
	var backupID int64
	for _, s := range list {
		if s.Task == "verified_backup" {
			backupID = s.ID
		}
	}
	if backupID == 0 {
		t.Fatal("verified_backup not seeded")
	}
	if err := sched.RunNow(ctx, backupID); err != nil {
		t.Fatal(err)
	}
	sched.Wait()
	if sc, _ := sched.Get(ctx, backupID); sc.LastStatus != "error" {
		t.Fatalf("fixture did not make the backup fail: %+v", sc)
	}
	got := eventsOfType(t, dbm, "system.backup_failed")
	if len(got) != 1 || !strings.HasPrefix(got[0], "error ") {
		t.Fatalf("want one error-level system.backup_failed event, got %v", got)
	}
}

// The alert must go out even when the activity database is the damaged part and cannot save it.
func TestFailedBackupIsAnnouncedWhenTheEventCannotBeSaved(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	bus := events.NewBus(dbm)
	sched := scheduler.New(dbm, bus, time.UTC)
	if err := sched.SeedDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	eng := worker.NewEngine(dbm, jobs.NewQueue(dbm), bus, nil, nil, nil, dir)
	eng.SetScheduler(sched, nil)
	if err := os.WriteFile(filepath.Join(dir, "backups"), []byte("not a folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Activity.ExecContext(ctx, "DROP TABLE events"); err != nil {
		t.Fatal(err)
	}
	ch, cancel := bus.Subscribe()
	defer cancel()
	var id int64
	if err := dbm.Main.QueryRow("SELECT id FROM schedules WHERE task = 'verified_backup'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := sched.RunNow(ctx, id); err != nil {
		t.Fatal(err)
	}
	sched.Wait()
	for {
		select {
		case ev := <-ch:
			if ev.Type == "system.backup_failed" {
				return
			}
		default:
			t.Fatal("nobody was told that the backup failed")
		}
	}
}

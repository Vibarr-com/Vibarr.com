package db

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

func autoVacuumMode(t *testing.T, conn *sql.DB) int {
	t.Helper()
	var mode int
	if err := conn.QueryRow("PRAGMA auto_vacuum").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	return mode
}

func TestNewMainDatabaseUsesIncrementalVacuum(t *testing.T) {
	m := openMaintenanceTestDB(t)
	if got := autoVacuumMode(t, m.Main); got != autoVacuumIncremental {
		t.Fatalf("main auto_vacuum = %d, want %d", got, autoVacuumIncremental)
	}
}

// The first compaction of a file in the old mode rewrites it once; every later one runs in small steps.
func TestMaintainSwitchesToIncrementalVacuumAndKeepsShrinking(t *testing.T) {
	m := openMaintenanceTestDB(t)
	ctx := context.Background()
	if got := autoVacuumMode(t, m.Activity); got == autoVacuumIncremental {
		t.Fatalf("fixture: activity database already incremental")
	}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	bulky := `{"detail":"` + strings.Repeat("x", 1500) + `"}`
	fillAndMaintain := func() {
		t.Helper()
		if err := m.WriteActivity(ctx, func(tx *sql.Tx) error {
			for i := 0; i < 40000; i++ {
				if _, err := tx.ExecContext(ctx, "INSERT INTO events (type, ts, data_json) VALUES ('test.event', ?, ?)", ts, bulky); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Activity.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
			t.Fatal(err)
		}
		before := fileSizeBytes(m.activityPath)
		if _, err := m.Activity.ExecContext(ctx, "DELETE FROM events"); err != nil {
			t.Fatal(err)
		}
		rep := m.Maintain(ctx, time.Now())
		if !rep.ActivityVacuumed {
			t.Fatal("activity database was not compacted")
		}
		if after := fileSizeBytes(m.activityPath); after > before/2 {
			t.Fatalf("activity.db still %d bytes (was %d)", after, before)
		}
	}
	fillAndMaintain()
	if got := autoVacuumMode(t, m.Activity); got != autoVacuumIncremental {
		t.Fatalf("activity auto_vacuum after compaction = %d, want %d", got, autoVacuumIncremental)
	}
	fillAndMaintain()
	var check string
	if err := m.Activity.QueryRow("PRAGMA integrity_check").Scan(&check); err != nil || check != "ok" {
		t.Fatalf("integrity_check = %q, %v", check, err)
	}
}

package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// Pruning rows only moves pages to SQLite's free list; the file keeps its size. When maintenance leaves
// a database mostly empty it must give the space back to the filesystem.
func TestMaintainShrinksActivityFileAfterPruningMostOfIt(t *testing.T) {
	m := openMaintenanceTestDB(t)
	ctx := context.Background()
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	bulky := `{"detail":"` + strings.Repeat("x", 1500) + `"}`
	insert := func(n int, data string) {
		t.Helper()
		if err := m.WriteActivity(ctx, func(tx *sql.Tx) error {
			for i := 0; i < n; i++ {
				if _, err := tx.ExecContext(ctx, "INSERT INTO events (type, ts, data_json) VALUES ('test.event', ?, ?)", ts, data); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	insert(40000, bulky)
	insert(maxActivityEvents, `{}`)
	if _, err := m.Activity.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	before := fileSizeBytes(m.activityPath)
	if before < 2*vacuumMinWasteBytes {
		t.Fatalf("fixture too small to exercise the shrink threshold: %d bytes", before)
	}

	rep := m.Maintain(ctx, time.Now())
	if rep.ExcessEventsPruned != 40000 {
		t.Fatalf("ExcessEventsPruned = %d, want 40000", rep.ExcessEventsPruned)
	}
	after := fileSizeBytes(m.activityPath)
	if after > before/2 {
		t.Errorf("activity.db is still %d bytes after pruning (was %d): free pages were not returned to the filesystem", after, before)
	}
	if !rep.ActivityVacuumed {
		t.Error("report does not say the activity database was compacted")
	}
	if wal := fileSizeBytes(m.activityPath + "-wal"); wal > walTruncateThreshold {
		t.Errorf("WAL left at %d bytes after compaction", wal)
	}
	var n int
	var check string
	if err := m.Activity.QueryRowContext(ctx, "SELECT COUNT(*) FROM events").Scan(&n); err != nil || n != maxActivityEvents {
		t.Errorf("events after maintenance = %d (err=%v), want %d", n, err, maxActivityEvents)
	}
	if err := m.Activity.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&check); err != nil || check != "ok" {
		t.Errorf("integrity_check after compaction = %q err=%v", check, err)
	}
	if _, err := os.Stat(m.activityPath); err != nil {
		t.Fatal(err)
	}
}

// Below the waste thresholds maintenance must not rewrite the file.
func TestMaintainDoesNotCompactWhenLittleSpaceIsFree(t *testing.T) {
	m := openMaintenanceTestDB(t)
	ctx := context.Background()
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	if err := m.WriteActivity(ctx, func(tx *sql.Tx) error {
		for i := 0; i < 2000; i++ {
			if _, err := tx.ExecContext(ctx, "INSERT INTO events (type, ts, data_json) VALUES ('test.event', ?, ?)", ts, fmt.Sprintf(`{"n":%d}`, i)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if rep := m.Maintain(ctx, time.Now()); rep.ActivityVacuumed || rep.MainVacuumed {
		t.Fatalf("compacted a database with almost no free pages: %+v", rep)
	}
}

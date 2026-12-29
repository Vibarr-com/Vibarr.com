package db

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// The pragmas that protect the files (WAL journal, synchronous NORMAL, foreign keys, busy timeout, WAL
// size limit) must hold on every connection the pool opens, not only the first one.
func TestDurabilityPragmasHoldOnEveryPooledConnection(t *testing.T) {
	dir := t.TempDir()
	dbm, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()

	dbm.Main.SetConnMaxLifetime(time.Nanosecond)
	dbm.Activity.SetConnMaxLifetime(time.Nanosecond)
	dbm.Cache.SetConnMaxLifetime(time.Nanosecond)

	wantCommon := map[string]string{
		"journal_mode":       "wal",
		"foreign_keys":       "1",
		"busy_timeout":       "5000",
		"journal_size_limit": "67108864",
	}
	for round := 0; round < 3; round++ {
		time.Sleep(2 * time.Millisecond)
		for pragma, expected := range wantCommon {
			var gotMain, gotActivity, gotCache string
			if err := dbm.Main.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&gotMain); err != nil {
				t.Fatalf("main PRAGMA %s: %v", pragma, err)
			}
			if err := dbm.Activity.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&gotActivity); err != nil {
				t.Fatalf("activity PRAGMA %s: %v", pragma, err)
			}
			if err := dbm.Cache.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&gotCache); err != nil {
				t.Fatalf("cache PRAGMA %s: %v", pragma, err)
			}
			if gotMain != expected || gotActivity != expected || gotCache != expected {
				t.Errorf("round %d: PRAGMA %s main=%q activity=%q cache=%q, want %q", round, pragma, gotMain, gotActivity, gotCache, expected)
			}
		}
		var syncMain, syncAct, syncCache string
		_ = dbm.Main.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncMain)
		_ = dbm.Activity.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncAct)
		_ = dbm.Cache.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncCache)
		if syncMain != "2" || syncAct != "1" || syncCache != "1" {
			t.Errorf("round %d: PRAGMA synchronous main=%q activity=%q cache=%q, want 2/1/1", round, syncMain, syncAct, syncCache)
		}
	}
}

package db

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// Bounded memory PRAGMAs must be active on every connection of both databases, including after recycling.
func TestBoundedMemoryPragmasSurviveConnectionRecycle(t *testing.T) {
	dir := t.TempDir()
	dbm, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer dbm.Close()
	ctx := context.Background()

	check := func(label string, q func(string) (int64, error)) {
		t.Helper()
		cases := []struct {
			pragma string
			want   int64
		}{
			{"cache_size", SQLiteCacheSizeKiB},
			{"mmap_size", SQLiteMmapSize},
			{"wal_autocheckpoint", SQLiteWALAutoCheckpoint},
			{"temp_store", sqliteTempStoreFileNumber},
		}
		for _, c := range cases {
			got, err := q("PRAGMA " + c.pragma)
			if err != nil {
				t.Fatalf("%s PRAGMA %s: %v", label, c.pragma, err)
			}
			if got != c.want {
				t.Errorf("%s PRAGMA %s = %d, want %d", label, c.pragma, got, c.want)
			}
		}
	}

	dbm.Main.SetConnMaxLifetime(time.Nanosecond)
	dbm.Activity.SetConnMaxLifetime(time.Nanosecond)
	time.Sleep(2 * time.Millisecond)

	check("main", func(q string) (int64, error) {
		var v int64
		err := dbm.Main.QueryRowContext(ctx, q).Scan(&v)
		return v, err
	})
	check("activity", func(q string) (int64, error) {
		var v int64
		err := dbm.Activity.QueryRowContext(ctx, q).Scan(&v)
		return v, err
	})
}

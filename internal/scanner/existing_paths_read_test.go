package scanner

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

// Listing the tracked files of a large library must not queue behind a running write, nor keep
// writes waiting while it reads.
func TestQueryExistingPathsDoesNotUseTheWriteConnection(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, e := tx.ExecContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'A', 2020, '2024-01-01T00:00:00Z', '2024-01-01T00:00:00Z')")
		if e != nil {
			return e
		}
		id, _ := res.LastInsertId()
		_, e = tx.ExecContext(ctx, "INSERT INTO slots (title_id, label, profile, status, file_path, created_at, updated_at) VALUES (?, 'HD', 'p', 'available', 'Movies/A (2020)/a.mkv', '2024-01-01T00:00:00Z', '2024-01-01T00:00:00Z')", id)
		return e
	}); err != nil {
		t.Fatal(err)
	}

	busy, err := dbm.Main.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()

	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	got := QueryExistingPaths(qctx, dbm)
	if !got[PathKey("Movies/A (2020)/a.mkv")] {
		t.Fatalf("tracked file not listed while a write was running: %v", got)
	}
}

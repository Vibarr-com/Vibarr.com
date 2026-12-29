package db_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

// A snapshot of a large database takes many seconds. It must read through its own connection: if it
// needed the server's single connection, every request would wait for the whole backup.
func TestCreateVerifiedBackupDoesNotNeedTheServerConnection(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 1, 'Committed', 2016, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Occupy the only pooled connection, as a slow request would.
	held, err := dbm.Main.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	bctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	name, _, err := dbm.CreateVerifiedBackup(bctx, filepath.Join(dir, "backups"), "manual")
	if err != nil {
		t.Fatalf("backup waited for the server connection: %v", err)
	}

	snap, err := sql.Open("sqlite", db.SQLiteFileURI(filepath.Join(dir, "backups", name), true))
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	var title string
	if err := snap.QueryRow("SELECT title FROM titles WHERE tmdb_id = 1").Scan(&title); err != nil || title != "Committed" {
		t.Fatalf("snapshot is missing committed data: %q err=%v", title, err)
	}
}

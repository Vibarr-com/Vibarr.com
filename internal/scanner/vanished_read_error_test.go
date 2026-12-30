package scanner

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

// The missing-file check decides whether storage is offline from how many tracked files it saw,
// so a list it could not read completely must stop the check instead of being trusted.
func TestMissingFileCheckStopsWhenTrackedFilesCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	const ts = "2024-01-01T00:00:00Z"
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		// A year that cannot be read as a number stands in for any row-level read error.
		res, e := tx.ExecContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'A', 'unknown', ?, ?)", ts, ts)
		if e != nil {
			return e
		}
		id, _ := res.LastInsertId()
		_, e = tx.ExecContext(ctx, "INSERT INTO slots (title_id, label, profile, status, file_path, created_at, updated_at) VALUES (?, 'HD', 'p', 'available', 'Movies/A/a.mkv', ?, ?)", id, ts, ts)
		return e
	}); err != nil {
		t.Fatal(err)
	}

	cleared, _, err := clearVanishedFilesInRoot(ctx, dbm, t.TempDir(), RootTarget{}, ts)
	if err == nil {
		t.Fatalf("an unreadable tracked file was skipped silently (cleared=%d)", cleared)
	}
}

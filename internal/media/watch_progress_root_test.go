package media

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestUpdateLibraryPathsScopesWatchProgressToMainRoot(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	now := "2026-12-17T00:00:00Z"
	mainID := "11111111111111111111111111111111"
	nasID := "22222222222222222222222222222222"
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO users (id, username, password_hash, role, created_at) VALUES (1, 'owner', 'hash', 'owner', ?)`, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO library_roots (id, label, path, is_main, created_at, updated_at) VALUES (?, 'Main', ?, 1, ?, ?)`, mainID, filepath.Join(dir, "main"), now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO library_roots (id, label, path, is_main, created_at, updated_at) VALUES (?, 'NAS', ?, 0, ?, ?)`, nasID, filepath.Join(dir, "nas"), now, now); err != nil {
			return err
		}
		// Identical rel_path in main root (scope "") and secondary NAS root.
		if _, err := tx.ExecContext(ctx, `INSERT INTO watch_progress (user_id, root_id, rel_path, position_s, duration_s, completed, updated_at) VALUES (1, '', 'Movies/same.mkv', 600, 3600, 0, ?)`, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO watch_progress (user_id, root_id, rel_path, position_s, duration_s, completed, updated_at) VALUES (1, ?, 'Movies/same.mkv', 1800, 3600, 0, ?)`, nasID, now); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	store := NewTranscodeStore(dbm)
	if err := store.UpdateLibraryPaths(ctx, "Movies/same.mkv", "Movies/same.mp4", 123456); err != nil {
		t.Fatalf("UpdateLibraryPaths: %v", err)
	}

	var mainPath, nasPath string
	if err := dbm.ReadMain().QueryRowContext(ctx, `SELECT rel_path FROM watch_progress WHERE user_id = 1 AND root_id = ''`).Scan(&mainPath); err != nil {
		t.Fatal(err)
	}
	if err := dbm.ReadMain().QueryRowContext(ctx, `SELECT rel_path FROM watch_progress WHERE user_id = 1 AND root_id = ?`, nasID).Scan(&nasPath); err != nil {
		t.Fatal(err)
	}
	if mainPath != "Movies/same.mp4" {
		t.Fatalf("main root watch_progress = %q, want Movies/same.mp4", mainPath)
	}
	if nasPath != "Movies/same.mkv" {
		t.Fatalf("secondary root watch_progress was mutated to %q, want Movies/same.mkv", nasPath)
	}
}

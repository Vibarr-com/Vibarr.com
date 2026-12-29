package cleanup

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestRenameNoClobberRefusesExistingDestination(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	dst := filepath.Join(dir, "dst.mkv")
	if err := os.WriteFile(src, []byte("old-trash"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("new-import"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := renameNoClobber(src, dst); !errors.Is(err, ErrRestoreCollision) {
		t.Fatalf("renameNoClobber into existing dst = %v, want ErrRestoreCollision", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "new-import" {
		t.Fatalf("existing destination was overwritten: got=%q err=%v", string(got), err)
	}
}

func TestKeepTrashedTitleFilesPreventsAutoPurge(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := NewService(dbm)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO library_trash (original_rel_path, trash_rel_path, title_id, episode_id, media_type, title_name, size_bytes, reason, rule_id, trashed_at, expires_at)
			 VALUES ('Movies/Kept.mkv', '.vibarr-trash/x_Kept.mkv', 77, 0, 'movie', 'Kept', 1024, ?, 0, '2026-01-01T00:00:00Z', '2026-01-08T00:00:00Z')`,
			reasonTitleDeleted,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	svc.KeepTrashedTitleFiles(ctx, 77)

	var reason string
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT reason FROM library_trash WHERE title_id = 77").Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if reason != "cleanup" {
		t.Fatalf("expected reason downgraded to 'cleanup', got %q", reason)
	}
}

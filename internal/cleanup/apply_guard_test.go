package cleanup

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestVerifyItemSafeToPruneNowAndMarkPrunedRowCheck(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	oldTS := now.Add(-72 * time.Hour).Format(time.RFC3339Nano)
	svc := NewService(dbm)
	svc.now = func() time.Time { return now }

	var titleID, slotID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at)
			 VALUES ('movie', 555, 'Upgrade Guard Film', 2020, 1, ?, ?)`, oldTS, oldTS)
		if err != nil {
			return err
		}
		titleID, _ = res.LastInsertId()
		res, err = tx.ExecContext(ctx,
			`INSERT INTO slots (title_id, label, profile, status, file_path, file_size_bytes, created_at, updated_at)
			 VALUES (?, 'Main', '1080p', 'available', 'Movies/Film.mkv', 1000, ?, ?)`, titleID, oldTS, oldTS)
		if err != nil {
			return err
		}
		slotID, _ = res.LastInsertId()
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	it := RunItem{Kind: "slot", ItemID: slotID, TitleID: titleID, RelPath: "Movies/Film.mkv"}
	if reason := svc.verifyItemSafeToPruneNow(ctx, it); reason != "" {
		t.Fatalf("expected old unchanged slot to be safe to prune, got %q", reason)
	}

	// Simulate an upgrade landing at the same path during a long Apply run.
	freshTS := now.Add(-10 * time.Minute).Format(time.RFC3339Nano)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE slots SET updated_at = ? WHERE id = ?", freshTS, slotID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if reason := svc.verifyItemSafeToPruneNow(ctx, it); reason == "" {
		t.Fatal("expected recently updated slot to be refused before move")
	}

	// markPruned must fail if file_path no longer matches.
	if err := svc.markPruned(ctx, "slot", slotID, "Movies/Other.mkv"); err == nil {
		t.Fatal("expected markPruned with mismatched file_path to return an error")
	}
}

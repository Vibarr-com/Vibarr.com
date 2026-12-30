package cleanup

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestLeavingSoonGraceDoesNotLeakAcrossDifferentItemsWithSameRelPath(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	rule := Rule{ID: 7, GraceDays: 7}
	expired := now.Add(-48 * time.Hour).Format(time.RFC3339)
	flagged := now.Add(-10 * 24 * time.Hour).Format(time.RFC3339)

	// Seed an already-expired Leaving Soon entry for item_id=101 at Movies/Dune/Dune.mkv.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO cleanup_leaving_soon (rule_id, kind, item_id, title_id, rel_path, title_name, poster_url, size_bytes, first_flagged_at, delete_after_at, status, updated_at)
			 VALUES (7, 'slot', 101, 1, 'Movies/Dune/Dune.mkv', 'Dune', '', 1000, ?, ?, 'pending', ?)`,
			flagged, expired, flagged,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Same item (101) has passed its grace window -> allowed.
	ok, reason := svc.checkLeavingSoonGate(ctx, rule, RunItem{
		Kind:      "slot",
		ItemID:    101,
		TitleID:   1,
		RelPath:   "Movies/Dune/Dune.mkv",
		TitleName: "Dune",
		Action:    "would_delete",
	})
	if !ok || reason != "" {
		t.Fatalf("same item after expired grace = (%v, %q), want (true, \"\")", ok, reason)
	}

	// Different item (202) at the same relative path in another library root must NOT inherit the expired grace window!
	ok2, reason2 := svc.checkLeavingSoonGate(ctx, rule, RunItem{
		Kind:      "slot",
		ItemID:    202,
		TitleID:   2,
		RelPath:   "Movies/Dune/Dune.mkv",
		TitleName: "Dune",
		Action:    "would_delete",
	})
	if ok2 || reason2 != "leaving_soon_grace" {
		t.Fatalf("different item with same rel_path = (%v, %q), want (false, \"leaving_soon_grace\")", ok2, reason2)
	}
}

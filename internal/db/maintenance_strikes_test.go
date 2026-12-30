package db

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestMaintainPrunesStaleQueueStrikes(t *testing.T) {
	dir := t.TempDir()
	dbm, err := Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	now := time.Now().UTC()
	oldTS := now.Add(-60 * 24 * time.Hour).Format(time.RFC3339Nano)
	recentTS := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)

	for _, row := range []struct {
		ext, ts string
	}{
		{"old-1", oldTS},
		{"old-2", oldTS},
		{"fresh-1", recentTS},
	} {
		if _, err := dbm.Main.ExecContext(ctx,
			"INSERT INTO swaparr_strikes (client_id, external_id, release_title, strikes, last_reason, status, updated_at) VALUES (1, ?, 'Example.2025', 1, 'stalled', 'watching', ?)",
			row.ext, row.ts,
		); err != nil {
			t.Fatal(err)
		}
	}

	rep := dbm.Maintain(ctx, now)
	if rep.OldQueueStrikesPruned != 2 {
		t.Fatalf("OldQueueStrikesPruned = %d, want 2", rep.OldQueueStrikesPruned)
	}
	var left int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM swaparr_strikes").Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 1 {
		t.Fatalf("remaining swaparr_strikes = %d, want 1", left)
	}
}

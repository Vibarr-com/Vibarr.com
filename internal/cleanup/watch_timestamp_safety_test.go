package cleanup

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCompletedWatchWithUnparseableTimeIsProtectedAsRecent(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	ts := "2026-01-01T00:00:00Z"
	var userID, titleID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', ?) RETURNING id`,
			ts,
		).Scan(&userID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'Watched Film', 2025, ?, ?) RETURNING id`,
			ts, ts,
		).Scan(&titleID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO watch_progress (user_id, title_id, rel_path, position_s, duration_s, completed, updated_at) VALUES (?, ?, 'movies/Watched Film.mkv', 7200, 7200, 1, 'corrupt-timestamp')`,
			userID, titleID,
		)
		return err
	}); err != nil {
		t.Fatalf("seed watch_progress: %v", err)
	}

	svc := NewService(dbm)
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	rc := rawCandidate{kind: "slot", titleID: titleID, relPath: "movies/Watched Film.mkv"}
	status, _, _ := svc.evaluateWatchStatus(ctx, rc, now.Add(-30*24*time.Hour), now.Add(-30*24*time.Hour), "any", 1)
	if status != "recently_watched" {
		t.Fatalf("completed watch with unparseable timestamp got status %q, want recently_watched (fail-safe)", status)
	}
}

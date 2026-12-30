package auth_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
)

func TestWeeklyUsageReturnsZeroForNonPositiveUserID(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO requests (user_id, requested_by, media_type, tmdb_id, title, year, status, notes, created_at, updated_at) "+
				"VALUES (0, 'legacy_member', 'movie', 603, 'The Matrix', 1999, 'pending', '', ?, ?)",
			now, now,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(dbm, 168)
	if got := authSvc.WeeklyUsage(ctx, 0, "local-lan"); got != 0 {
		t.Fatalf("WeeklyUsage(0, \"local-lan\") = %d, want 0 (leaked legacy user_id=0 rows)", got)
	}
}

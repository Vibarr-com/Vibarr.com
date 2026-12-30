package requests_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/requests"
)

func TestListForUserRejectsNonPositiveUserID(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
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

	svc := requests.NewService(dbm, nil, nil)
	got, err := svc.ListForUser(ctx, 0, "local-lan")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("ListForUser(0, \"local-lan\") leaked %d legacy user_id=0 requests: %+v", len(got), got)
	}
}

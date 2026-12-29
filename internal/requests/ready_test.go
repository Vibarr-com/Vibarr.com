package requests_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestReadyNoticeOnlyForRequesterAndOnlyOnce(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	svc := requests.NewService(dbm, movies.NewService(dbm), tv.NewService(dbm))
	ctx := context.Background()
	setStatus := func(id int64, status string) {
		t.Helper()
		if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE requests SET status = ? WHERE id = ?", status, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	mine, err := svc.Create(ctx, "ann", requests.CreateInput{MediaType: "movie", TMDBID: 1, Title: "Mine", Year: 2020, UserID: 2})
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := svc.Create(ctx, "bob", requests.CreateInput{MediaType: "movie", TMDBID: 2, Title: "Theirs", Year: 2020, UserID: 3})
	if err != nil {
		t.Fatal(err)
	}
	if list, _ := svc.ReadyNotices(ctx, 2, "ann"); len(list) != 0 {
		t.Fatalf("pending request raised a notice: %+v", list)
	}
	if err := svc.DismissReadyNotice(ctx, 2, "ann", mine.ID); !errors.Is(err, requests.ErrNotFound) {
		t.Fatalf("dismiss before ready: err = %v, want ErrNotFound", err)
	}
	setStatus(mine.ID, "fulfilled")
	setStatus(theirs.ID, "fulfilled")

	list, err := svc.ReadyNotices(ctx, 2, "ann")
	if err != nil || len(list) != 1 || list[0].RequestID != mine.ID || list[0].Title != "Mine" {
		t.Fatalf("ann's notices = %+v (%v), want only her own", list, err)
	}
	if list, _ := svc.ReadyNotices(ctx, 0, "ann"); len(list) != 0 {
		t.Fatalf("an account without an id got notices: %+v", list)
	}
	if err := svc.DismissReadyNotice(ctx, 2, "ann", theirs.ID); !errors.Is(err, requests.ErrNotFound) {
		t.Fatalf("dismissing another account's notice: err = %v, want ErrNotFound", err)
	}
	if list, _ := svc.ReadyNotices(ctx, 3, "bob"); len(list) != 1 {
		t.Fatalf("bob's notice was lost: %+v", list)
	}
	for i := 0; i < 2; i++ {
		if err := svc.DismissReadyNotice(ctx, 2, "ann", mine.ID); err != nil {
			t.Fatalf("dismiss own notice (call %d): %v", i+1, err)
		}
	}
	if list, _ := svc.ReadyNotices(ctx, 2, "ann"); len(list) != 0 {
		t.Fatalf("notice came back after dismiss: %+v", list)
	}
}

// The schema step must be harmless when run again, and titles that were already complete before
// it must not all raise a notice on the first start after an upgrade.
func TestReadySeenSchemaStepRunsTwiceAndSkipsOldRequests(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	svc := requests.NewService(dbm, movies.NewService(dbm), tv.NewService(dbm))
	ctx := context.Background()

	old, err := svc.Create(ctx, "ann", requests.CreateInput{MediaType: "movie", TMDBID: 1, Title: "Old", Year: 2020, UserID: 2})
	if err != nil {
		t.Fatal(err)
	}
	step, err := os.ReadFile(filepath.Join("..", "db", "migrations", "main", "0017_request_ready_seen.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("DROP TABLE request_ready_seen"); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE requests SET status = 'fulfilled' WHERE id = ?", old.ID); err != nil {
			return err
		}
		for i := 0; i < 2; i++ {
			if _, err := tx.Exec(string(step)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("schema step run twice: %v", err)
	}
	if list, _ := svc.ReadyNotices(ctx, 2, "ann"); len(list) != 0 {
		t.Fatalf("a request completed before the upgrade raised a notice: %+v", list)
	}
}

package requests_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

// An approval whose seasons cannot be read must not go out, because no seasons means the whole show.
func TestApprovalWaitsWhenItsSeasonsCannotBeRead(t *testing.T) {
	ctx := context.Background()
	for _, autoAdd := range []bool{true, false} {
		dir := t.TempDir()
		dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = dbm.Close() })
		svc := requests.NewService(dbm, movies.NewService(dbm), tv.NewService(dbm))
		show, err := svc.Create(ctx, "member", requests.CreateInput{
			MediaType: "tv", TMDBID: 20, Title: "Show", Year: 2020,
			Targets: []requests.RequestTarget{{Scope: "season", SeasonNumber: 2}},
		})
		if err != nil {
			t.Fatal(err)
		}
		film, err := svc.Create(ctx, "member", requests.CreateInput{MediaType: "movie", TMDBID: 21, Title: "Film", Year: 2020})
		if err != nil {
			t.Fatal(err)
		}
		if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "ALTER TABLE request_targets RENAME TO request_targets_away")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		opts := requests.Options{AutoAddOnApprove: autoAdd}
		if got, err := svc.ApproveWith(ctx, show.ID, opts); err == nil || got.Status != "pending" {
			t.Errorf("auto-add %v: approve = %q, %v; want an error and the request back to pending", autoAdd, got.Status, err)
		}
		var status string
		if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT status FROM requests WHERE id = ?", show.ID).Scan(&status); err != nil || status != "pending" {
			t.Errorf("auto-add %v: stored status = %q, %v", autoAdd, status, err)
		}
		if got, err := svc.ApproveWith(ctx, film.ID, opts); err != nil || got.Status != "approved" {
			t.Errorf("auto-add %v: a movie has no seasons, approve = %q, %v", autoAdd, got.Status, err)
		}
	}
}

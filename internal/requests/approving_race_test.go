package requests

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestRequestStaysOpenWhileItsTitleIsBeingAdded(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := NewService(dbm, movies.NewService(dbm), tv.NewService(dbm))
	ctx := context.Background()
	in := CreateInput{MediaType: "movie", TMDBID: 9301, Title: "Halfway", Year: 2026, UserID: 2}
	r, err := svc.Create(ctx, "sam", in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApproveWith(ctx, r.ID, Options{}); err != nil {
		t.Fatal(err)
	}
	svc.approving.Store(r.ID, struct{}{})
	if _, err := svc.Deny(ctx, r.ID); !errors.Is(err, ErrNotPending) {
		t.Fatalf("deny during the add: err = %v, want ErrNotPending", err)
	}
	if _, err := svc.Create(ctx, "kim", in); !errors.Is(err, ErrDuplicateRequest) {
		t.Fatalf("second request during the add: err = %v, want ErrDuplicateRequest", err)
	}
	svc.approving.Delete(r.ID)
	if _, err := svc.Create(ctx, "kim", in); err != nil {
		t.Fatalf("request after the title went away: %v", err)
	}
}

package requests_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestCreateCapsPendingRequestsWithoutWeeklyQuota(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := requests.NewService(dbm, movies.NewService(dbm), tv.NewService(dbm))
	ctx := context.Background()
	for i := 1; i <= requests.MaxPendingPerAccount; i++ {
		if _, err := svc.Create(ctx, "m", requests.CreateInput{MediaType: "movie", TMDBID: int64(i), Title: "T", UserID: 2}); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	_, err = svc.Create(ctx, "m", requests.CreateInput{MediaType: "movie", TMDBID: 100000, Title: "T", UserID: 2})
	if !errors.Is(err, requests.ErrTooManyPending) {
		t.Fatalf("request past the pending cap: err = %v, want ErrTooManyPending", err)
	}
	if _, err := svc.Create(ctx, "other", requests.CreateInput{MediaType: "movie", TMDBID: 100001, Title: "T", UserID: 3}); err != nil {
		t.Fatalf("another account is not affected: %v", err)
	}
}

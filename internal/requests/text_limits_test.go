package requests_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestCreateRefusesOversizedTitleAndNotes(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := requests.NewService(dbm, movies.NewService(dbm), tv.NewService(dbm))
	ctx := context.Background()
	huge := strings.Repeat("x", 200<<10)
	if _, err := svc.Create(ctx, "m", requests.CreateInput{MediaType: "movie", TMDBID: 1, Title: huge, UserID: 2}); err == nil {
		t.Fatal("oversized title was stored")
	}
	if _, err := svc.Create(ctx, "m", requests.CreateInput{MediaType: "movie", TMDBID: 2, Title: "Fine", Notes: huge, UserID: 2}); err == nil {
		t.Fatal("oversized notes were stored")
	}
	if _, err := svc.Create(ctx, "m", requests.CreateInput{MediaType: "movie", TMDBID: 3, Title: "Fine", Notes: "please", UserID: 2}); err != nil {
		t.Fatalf("normal request: %v", err)
	}
}

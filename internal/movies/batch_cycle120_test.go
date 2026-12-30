package movies

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestImportMoviesBatchAndDedup_Cycle120(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := NewService(dbm)

	// Build 450 movies (spans 3 transaction chunks of 200) including an intentional duplicate TMDB ID and an untitled row.
	batch := make([]AddMovieInput, 0, 452)
	for i := 1; i <= 450; i++ {
		batch = append(batch, AddMovieInput{
			TMDBID:    int64(10000 + i),
			Title:     fmt.Sprintf("Movie %03d", i),
			Year:      2000 + (i % 25),
			PosterURL: "https://image.tmdb.org/t/p/w342/poster.jpg",
		})
	}
	batch = append(batch,
		AddMovieInput{TMDBID: 10001, Title: "Movie 001 Duplicate", Year: 2001},
		AddMovieInput{Title: "   ", Year: 2020},
	)

	imp, skip, reasons, err := svc.ImportMoviesBatch(ctx, batch)
	if err != nil {
		t.Fatalf("ImportMoviesBatch failed: %v", err)
	}
	if imp != 450 || skip != 2 || len(reasons) != 2 {
		t.Fatalf("expected 450 imported, 2 skipped, got imp=%d skip=%d reasons=%v", imp, skip, reasons)
	}

	// Re-importing the same 450 movies must be 100% idempotent (0 imported, 450 skipped).
	imp2, skip2, _, err := svc.ImportMoviesBatch(ctx, batch[:450])
	if err != nil {
		t.Fatalf("re-import failed: %v", err)
	}
	if imp2 != 0 || skip2 != 450 {
		t.Fatalf("expected 0 imported, 450 skipped on re-import, got imp=%d skip=%d", imp2, skip2)
	}
}

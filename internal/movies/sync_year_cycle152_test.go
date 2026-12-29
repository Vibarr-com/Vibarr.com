package movies

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

type stubMetaSource152 struct {
	hit *MetaHit
}

func (s stubMetaSource152) LookupMovie(_ context.Context, _ int64) (*MetaHit, error) {
	return s.hit, nil
}
func (s stubMetaSource152) ResolveMovie(_ context.Context, _ string, _ int) (int64, error) {
	return s.hit.TMDBID, nil
}

func TestCycle152SyncMetadataHydratesBlankYearPreservesExistingYear(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewService(dbm)
	ctx := context.Background()

	// 1. Movie scanned without year (year=0) should hydrate year from TMDB.
	m1, err := svc.AddMovie(ctx, AddMovieInput{Title: "Arrival", Year: 0})
	if err != nil {
		t.Fatal(err)
	}
	rep1, err := svc.SyncMetadata(ctx, stubMetaSource152{hit: &MetaHit{
		TMDBID:   329865,
		Title:    "Arrival",
		Year:     2016,
		Overview: "Linguistics.",
	}}, m1.ID, 329865)
	if err != nil {
		t.Fatalf("SyncMetadata m1: %v", err)
	}
	if !rep1.YearUpdated {
		t.Fatalf("expected YearUpdated=true for year=0 movie")
	}
	var gotY1 int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT year FROM titles WHERE id = ?", m1.ID).Scan(&gotY1)
	if gotY1 != 2016 {
		t.Fatalf("expected hydrated year 2016, got %d", gotY1)
	}

	// 2. Movie that already has a non-zero year must preserve it.
	m2, err := svc.AddMovie(ctx, AddMovieInput{Title: "Dune", Year: 2021})
	if err != nil {
		t.Fatal(err)
	}
	rep2, err := svc.SyncMetadata(ctx, stubMetaSource152{hit: &MetaHit{
		TMDBID: 438631,
		Title:  "Dune",
		Year:   2022,
	}}, m2.ID, 438631)
	if err != nil {
		t.Fatalf("SyncMetadata m2: %v", err)
	}
	if rep2.YearUpdated {
		t.Fatalf("expected YearUpdated=false when existing year is non-zero")
	}
	var gotY2 int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT year FROM titles WHERE id = ?", m2.ID).Scan(&gotY2)
	if gotY2 != 2021 {
		t.Fatalf("expected preserved year 2021, got %d", gotY2)
	}
}

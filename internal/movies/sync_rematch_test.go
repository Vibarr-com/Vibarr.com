package movies_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestSyncMetadataManualRematchReplacesPosterAndOverview(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()
	svc := movies.NewService(dbm)
	ctx := context.Background()

	m, err := svc.AddMovie(ctx, movies.AddMovieInput{
		TMDBID:    111,
		Title:     "Heat",
		Year:      1995,
		Overview:  "Wrong movie overview.",
		PosterURL: "https://image.tmdb.org/t/p/w342/wrong.jpg",
	})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}
	src := &fakeMovieMeta{hits: map[int64]*movies.MetaHit{
		949: {TMDBID: 949, Title: "Heat", Year: 1995, Overview: "A group of professional bank robbers.", PosterURL: "https://image.tmdb.org/t/p/w342/heat.jpg"},
	}}
	rep, err := svc.SyncMetadata(ctx, src, m.ID, 949)
	if err != nil {
		t.Fatalf("SyncMetadata: %v", err)
	}
	got, _ := svc.GetMovie(ctx, m.ID)
	if got.TMDBID != 949 || got.PosterURL != "https://image.tmdb.org/t/p/w342/heat.jpg" || got.Overview != "A group of professional bank robbers." {
		t.Fatalf("re-match kept the old movie's details: %+v", got)
	}
	if !rep.PosterUpdated || !rep.OverviewUpdated {
		t.Fatalf("report does not show the update: %+v", rep)
	}

	// Syncing again with the same id keeps details the user already has.
	if _, err := svc.SyncMetadata(ctx, &fakeMovieMeta{hits: map[int64]*movies.MetaHit{
		949: {TMDBID: 949, Overview: "Other text.", PosterURL: "https://image.tmdb.org/t/p/w342/other.jpg"},
	}}, m.ID, 0); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	got, _ = svc.GetMovie(ctx, m.ID)
	if got.PosterURL != "https://image.tmdb.org/t/p/w342/heat.jpg" {
		t.Fatalf("same-id sync replaced poster: %+v", got)
	}
}

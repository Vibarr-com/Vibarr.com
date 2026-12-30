package movies

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestUnicodeNormalizationDeduplicatesAndMatchesMovies(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	svc := NewService(dbm)

	// Add with NFD ("Cafe\u0301" = e + combining acute accent, common on macOS APFS).
	added, err := svc.AddMovie(ctx, AddMovieInput{Title: "Cafe\u0301 Society", Year: 2016})
	if err != nil {
		t.Fatalf("AddMovie NFD: %v", err)
	}
	if added.Title != "Caf\u00e9 Society" {
		t.Fatalf("stored title = %q, want canonical NFC %q", added.Title, "Caf\u00e9 Society")
	}

	// Re-adding with NFC must report duplicate, not create a second row.
	if _, err := svc.AddMovie(ctx, AddMovieInput{Title: "Caf\u00e9 Society", Year: 2016}); err == nil {
		t.Fatal("expected duplicate error when adding NFC version of existing movie")
	} else {
		var dup *ErrDuplicateMovie
		if !errors.As(err, &dup) || dup.ExistingID != added.ID {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	// Searching with NFD must find the stored NFC movie.
	found, err := svc.ListMoviesPage(ctx, ListOptions{Search: "Cafe\u0301"})
	if err != nil {
		t.Fatalf("ListMoviesPage: %v", err)
	}
	if len(found) != 1 || found[0].ID != added.ID {
		t.Fatalf("search with NFD returned %d results, want 1 (%d)", len(found), added.ID)
	}
}

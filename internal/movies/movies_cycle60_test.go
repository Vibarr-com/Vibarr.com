package movies_test

import (
	"context"
	"errors"
	"testing"

	"github.com/vibarr/vibarr/internal/movies"
)

// SQLite NOCASE/LOWER fold ASCII only; the title+year guard must fold full Unicode.
func TestCycle60AddMovieUnicodeCaseDedup(t *testing.T) {
	svc := movies.NewService(openTestDB(t))
	ctx := context.Background()

	first, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "AMÉLIE", Year: 2001})
	if err != nil {
		t.Fatal(err)
	}
	var dup *movies.ErrDuplicateMovie
	if _, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "amélie", Year: 2001}); !errors.As(err, &dup) || dup.ExistingID != first.ID {
		t.Fatalf("'amélie' must dedupe against 'AMÉLIE' (%d), got %v", first.ID, err)
	}
	if _, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "Amélie", Year: 2001}); !errors.As(err, &dup) {
		t.Fatalf("mixed-case Unicode duplicate must be refused, got %v", err)
	}
	// Different year stays distinct; different accents stay distinct.
	if _, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "amélie", Year: 2002}); err != nil {
		t.Fatalf("different year must be allowed: %v", err)
	}
	if _, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "amelie", Year: 2001}); err != nil {
		t.Fatalf("unaccented title is a different string and must be allowed: %v", err)
	}
	// A new add carrying a TMDB id is not blocked by a title-only twin that also has a TMDB id.
	if _, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "ÉTÉ", Year: 2010, TMDBID: 900001}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "été", Year: 2010, TMDBID: 900002}); err != nil {
		t.Fatalf("distinct TMDB ids must not collide: %v", err)
	}
}

package movies_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/vibarr/vibarr/internal/movies"
)

func TestCycle59AddMovieRejectsDuplicates(t *testing.T) {
	dbm := openTestDB(t)
	svc := movies.NewService(dbm)
	ctx := context.Background()

	first, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "1917", Year: 2019})
	if err != nil {
		t.Fatal(err)
	}
	// Same title, different case, same year, no TMDB id -> duplicate.
	_, err = svc.AddMovie(ctx, movies.AddMovieInput{Title: "  1917 ", Year: 2019})
	var dup *movies.ErrDuplicateMovie
	if !errors.As(err, &dup) || dup.ExistingID != first.ID {
		t.Fatalf("expected ErrDuplicateMovie(%d), got %v", first.ID, err)
	}
	if _, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "BLADE RUNNER 2049", Year: 2017}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "Blade Runner 2049", Year: 2017}); !errors.As(err, &dup) {
		t.Fatalf("case-insensitive duplicate must be refused, got %v", err)
	}
	// Remakes with the same title but a different year are distinct movies.
	if _, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "Dune", Year: 1984}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "Dune", Year: 2021, TMDBID: 438631}); err != nil {
		t.Fatal(err)
	}
	// Same TMDB id under a different title -> duplicate (friendly error, not a raw UNIQUE failure).
	if _, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "Dune: Part One", Year: 2021, TMDBID: 438631}); !errors.As(err, &dup) {
		t.Fatalf("TMDB duplicate must be ErrDuplicateMovie, got %v", err)
	}
	// Two different TMDB ids sharing a title+year are both allowed.
	if _, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "Twin", Year: 2000, TMDBID: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "Twin", Year: 2000, TMDBID: 2}); err != nil {
		t.Fatalf("distinct TMDB ids must not collide: %v", err)
	}
	// A TMDB-less add of a title already present with a TMDB id at the same year is a duplicate.
	if _, err := svc.AddMovie(ctx, movies.AddMovieInput{Title: "dune", Year: 2021}); !errors.As(err, &dup) {
		t.Fatalf("title+year match against a TMDB-backed row must be a duplicate, got %v", err)
	}
}

func TestCycle59ConcurrentAddMovieCreatesOneRow(t *testing.T) {
	dbm := openTestDB(t)
	svc := movies.NewService(dbm)
	ctx := context.Background()

	const n = 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	okCount, dupCount := 0, 0
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			in := movies.AddMovieInput{Title: "300", Year: 2006}
			if i%2 == 0 {
				in.Title = "300 "
			}
			_, err := svc.AddMovie(ctx, in)
			var dup *movies.ErrDuplicateMovie
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				okCount++
			case errors.As(err, &dup):
				dupCount++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if okCount != 1 || dupCount != n-1 {
		t.Fatalf("concurrent adds: ok=%d dup=%d, want 1/%d", okCount, dupCount, n-1)
	}
	var rows int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM titles WHERE media_type = 'movie'").Scan(&rows)
	if rows != 1 {
		t.Fatalf("expected exactly one movie row, got %d", rows)
	}
}

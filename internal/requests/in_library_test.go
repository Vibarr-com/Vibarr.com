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

func newLibraryServices(t *testing.T) (*requests.Service, *movies.Service, *tv.Service) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	m, s := movies.NewService(dbm), tv.NewService(dbm)
	return requests.NewService(dbm, m, s), m, s
}

func TestCreateRefusesTitleAlreadyInLibrary(t *testing.T) {
	svc, movieSvc, _ := newLibraryServices(t)
	ctx := context.Background()
	member := requests.Requester{UserID: 2, Username: "m", Role: "member"}

	if _, err := movieSvc.AddMovie(ctx, movies.AddMovieInput{TMDBID: 603, Title: "The Matrix", Year: 1999}); err != nil {
		t.Fatal(err)
	}
	_, err := svc.SubmitWorkflow(ctx, member, requests.CreateInput{MediaType: "movie", TMDBID: 603, Title: "The Matrix", Year: 1999}, requests.Gates{})
	if !errors.Is(err, requests.ErrAlreadyInLibrary) {
		t.Fatalf("request for a movie in the library: err = %v, want ErrAlreadyInLibrary", err)
	}
	// The same TMDB number as a series is a different title.
	if _, err := svc.SubmitWorkflow(ctx, member, requests.CreateInput{MediaType: "tv", TMDBID: 603, Title: "Other Show", Year: 2001}, requests.Gates{}); err != nil {
		t.Fatalf("tv request with a movie's number: %v", err)
	}
	list, err := svc.ListForUser(ctx, 2, "m")
	if err != nil || len(list) != 1 {
		t.Fatalf("member rows = %d (%v), want only the tv request", len(list), err)
	}
}

func TestCreateAllowsMoreSeasonsOfSeriesInLibrary(t *testing.T) {
	svc, _, tvSvc := newLibraryServices(t)
	ctx := context.Background()
	member := requests.Requester{UserID: 2, Username: "m", Role: "member"}

	if _, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{TMDBID: 1399, Title: "Thrones", Year: 2011, InitialSeasons: 1, EpsPerSeason: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SubmitWorkflow(ctx, member, requests.CreateInput{MediaType: "tv", TMDBID: 1399, Title: "Thrones", Year: 2011}, requests.Gates{}); !errors.Is(err, requests.ErrAlreadyInLibrary) {
		t.Fatalf("whole-series request for a series in the library: err = %v", err)
	}
	season := []requests.RequestTarget{{Scope: "season", SeasonNumber: 2}}
	if _, err := svc.SubmitWorkflow(ctx, member, requests.CreateInput{MediaType: "tv", TMDBID: 1399, Title: "Thrones", Year: 2011, Targets: season}, requests.Gates{}); err != nil {
		t.Fatalf("a season of a series in the library must still be requestable: %v", err)
	}
}

func TestTypedRequestRefusesTitleAlreadyInLibrary(t *testing.T) {
	svc, movieSvc, tvSvc := newLibraryServices(t)
	ctx := context.Background()
	if _, err := movieSvc.AddMovie(ctx, movies.AddMovieInput{TMDBID: 603, Title: "The Matrix", Year: 1999}); err != nil {
		t.Fatal(err)
	}
	if _, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{TMDBID: 1399, Title: "Thrones", Year: 2011, InitialSeasons: 1, EpsPerSeason: 2}); err != nil {
		t.Fatal(err)
	}
	season := []requests.RequestTarget{{Scope: "season", SeasonNumber: 2}}
	for _, c := range []struct {
		in   requests.CreateInput
		want error
	}{
		{requests.CreateInput{MediaType: "movie", Title: "the matrix"}, requests.ErrAlreadyInLibrary},
		{requests.CreateInput{MediaType: "movie", Title: "The Matrix", Year: 1999}, requests.ErrAlreadyInLibrary},
		{requests.CreateInput{MediaType: "tv", Title: "Thrones"}, requests.ErrAlreadyInLibrary},
		{requests.CreateInput{MediaType: "movie", Title: "The Matrix", Year: 2031}, nil},
		{requests.CreateInput{MediaType: "movie", Title: "The Matrix Reloaded"}, nil},
		{requests.CreateInput{MediaType: "tv", Title: "Thrones", Targets: season}, nil},
	} {
		if _, err := svc.Create(ctx, "sam", c.in); !errors.Is(err, c.want) {
			t.Errorf("%s %q (%d) with %d parts: err = %v, want %v", c.in.MediaType, c.in.Title, c.in.Year, len(c.in.Targets), err, c.want)
		}
	}
}

func TestApprovingATypedRequestWithoutAYearUsesTheLibraryEntry(t *testing.T) {
	svc, movieSvc, tvSvc := newLibraryServices(t)
	ctx := context.Background()
	movie, err := svc.Create(ctx, "sam", requests.CreateInput{MediaType: "movie", Title: "sintel"})
	if err != nil {
		t.Fatal(err)
	}
	// Added by someone else while the request was waiting.
	if _, err := movieSvc.AddMovie(ctx, movies.AddMovieInput{TMDBID: 45745, Title: "Sintel", Year: 2010}); err != nil {
		t.Fatal(err)
	}
	if _, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{TMDBID: 1399, Title: "Thrones", Year: 2011, InitialSeasons: 1, EpsPerSeason: 2}); err != nil {
		t.Fatal(err)
	}
	show, err := svc.Create(ctx, "sam", requests.CreateInput{MediaType: "tv", Title: "Thrones", Targets: []requests.RequestTarget{{Scope: "season", SeasonNumber: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{movie.ID, show.ID} {
		if _, err := svc.Approve(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	films, err := movieSvc.ListMovies(ctx)
	if err != nil || len(films) != 1 {
		t.Errorf("the library has %d entries for one film (%v)", len(films), err)
	}
	shows, err := tvSvc.ListSeries(ctx)
	if err != nil || len(shows) != 1 {
		t.Errorf("the library has %d entries for one show (%v)", len(shows), err)
	}
}

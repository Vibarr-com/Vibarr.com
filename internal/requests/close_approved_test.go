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

func openRequestsWithLibrary(t *testing.T) (*requests.Service, *movies.Service, *tv.Service) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	mSvc, tSvc := movies.NewService(dbm), tv.NewService(dbm)
	return requests.NewService(dbm, mSvc, tSvc), mSvc, tSvc
}

func TestTitleCanBeRequestedAgainAfterItWasDeleted(t *testing.T) {
	svc, mSvc, tSvc := openRequestsWithLibrary(t)
	ctx := context.Background()

	film := requests.CreateInput{MediaType: "movie", TMDBID: 9101, Title: "Deleted Film", Year: 2026, UserID: 2}
	first, err := svc.Create(ctx, "sam", film)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	movs, err := mSvc.ListMovies(ctx)
	if err != nil || len(movs) != 1 {
		t.Fatalf("approved film not added: %+v err=%v", movs, err)
	}
	if err := mSvc.DeleteMovie(ctx, movs[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, "sam", film); err != nil {
		t.Fatalf("requesting a deleted film again: %v", err)
	}
	if _, err := svc.Create(ctx, "kim", film); !errors.Is(err, requests.ErrDuplicateRequest) {
		t.Fatalf("second open request: err = %v, want ErrDuplicateRequest", err)
	}

	season := requests.CreateInput{
		MediaType: "tv", TMDBID: 9102, Title: "Deleted Show", Year: 2026, UserID: 2,
		Targets: []requests.RequestTarget{{Scope: "season", SeasonNumber: 1}},
	}
	show, err := svc.Create(ctx, "sam", season)
	if err != nil {
		t.Fatal(err)
	}
	var seriesID int64
	svc.OnApprovedAdd = func(_ string, id int64, _ bool) { seriesID = id }
	if _, err := svc.Approve(ctx, show.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, "sam", season); !errors.Is(err, requests.ErrDuplicateRequest) {
		t.Fatalf("season of a series still in the library: err = %v, want ErrDuplicateRequest", err)
	}
	if err := tSvc.DeleteSeries(ctx, seriesID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, "sam", season); err != nil {
		t.Fatalf("requesting a season of a deleted series again: %v", err)
	}
}

func TestDenyClosesApprovedRequestWithoutTitle(t *testing.T) {
	svc, mSvc, _ := openRequestsWithLibrary(t)
	ctx := context.Background()
	if _, err := svc.SaveOptions(ctx, requests.OptionsPatch{AutoAddOnApprove: boolP(false)}); err != nil {
		t.Fatal(err)
	}

	in := requests.CreateInput{MediaType: "movie", TMDBID: 9201, Title: "Never Added", Year: 2026, UserID: 2}
	r, err := svc.Create(ctx, "sam", in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	// The owner adds such titles by hand or elsewhere, so the approved request still holds the title.
	if _, err := svc.Create(ctx, "kim", in); !errors.Is(err, requests.ErrDuplicateRequest) {
		t.Fatalf("approved title waiting for the owner: err = %v, want ErrDuplicateRequest", err)
	}
	closed, err := svc.Deny(ctx, r.ID)
	if err != nil || closed.Status != "denied" {
		t.Fatalf("closing an approved request without a title: %+v err=%v", closed, err)
	}
	if _, err := svc.Create(ctx, "kim", in); err != nil {
		t.Fatalf("requesting again after the owner closed it: %v", err)
	}

	in.TMDBID, in.Title = 9202, "In Library"
	kept, err := svc.Create(ctx, "sam", in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, kept.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := mSvc.AddMovie(ctx, movies.AddMovieInput{TMDBID: 9202, Title: "In Library", Year: 2026}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Deny(ctx, kept.ID); !errors.Is(err, requests.ErrNotPending) {
		t.Fatalf("denying a request whose title is in the library: err = %v, want ErrNotPending", err)
	}
}

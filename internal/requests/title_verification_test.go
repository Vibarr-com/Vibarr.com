package requests_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/blacklist"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestAutoApproveVerifiesTMDBTitleAgainstBlacklist(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := requests.NewService(dbm, movies.NewService(dbm), tv.NewService(dbm))
	svc.LookupTitle = func(_ context.Context, mediaType string, tmdbID int64) (string, int, bool, error) {
		if mediaType == "movie" && tmdbID == 176 {
			return "Saw", 2004, true, nil
		}
		if mediaType == "movie" && tmdbID == 550 {
			return "Fight Club", 1999, true, nil
		}
		return "", 0, false, errors.New("lookup unavailable")
	}

	bl := blacklist.NewService(dbm)
	if _, err := bl.Add(ctx, blacklist.AddInput{
		Scope: "global", TMDBID: 176, MediaType: "movie", Title: "Saw", Year: 2004,
	}); err != nil {
		t.Fatalf("blacklist Add: %v", err)
	}
	gates := requests.Gates{GlobalBlock: bl.CheckGlobalBlock}
	member := requests.Requester{UserID: 2, Username: "member", Role: "member", AutoApprove: true}

	// 1. An accented spelling of a blocked title is refused even with an unrelated TMDB ID.
	if _, err := svc.SubmitWorkflow(ctx, member, requests.CreateInput{
		MediaType: "movie", TMDBID: 550, Title: "Sáw", Year: 2004,
	}, gates); !errors.Is(err, requests.ErrGloballyBlocked) {
		t.Fatalf("accented blocked title: want ErrGloballyBlocked, got %v", err)
	}

	// A false title with an allowed TMDB ID (550) stores the canonical looked-up title
	// ("Fight Club", 1999), never the submitted one.
	res, err := svc.SubmitWorkflow(ctx, member, requests.CreateInput{
		MediaType: "movie", TMDBID: 550, Title: "Something Else", Year: 2004,
	}, gates)
	if err != nil {
		t.Fatalf("allowed TMDB ID request failed: %v", err)
	}
	if !res.AutoApproved {
		t.Fatalf("expected verified allowed TMDB ID to auto-approve")
	}
	if res.Request.Title != "Fight Club" || res.Request.Year != 1999 {
		t.Fatalf("stored request = (%q, %d), want (\"Fight Club\", 1999)", res.Request.Title, res.Request.Year)
	}

	// 2. Benign false title with a blocked film's TMDB ID is caught via canonical lookup.
	if _, err := svc.SubmitWorkflow(ctx, member, requests.CreateInput{
		MediaType: "movie", TMDBID: 176, Title: "Totally Benign Film", Year: 2004,
	}, gates); !errors.Is(err, requests.ErrGloballyBlocked) {
		t.Fatalf("false title with blocked TMDB ID: want ErrGloballyBlocked, got %v", err)
	}

	// 3. When TMDB lookup fails, auto-approve is suppressed and the request waits for owner review.
	unverified, err := svc.SubmitWorkflow(ctx, member, requests.CreateInput{
		MediaType: "movie", TMDBID: 999999, Title: "Unknown Film", Year: 2024,
	}, gates)
	if err != nil {
		t.Fatalf("unverified TMDB ID request failed: %v", err)
	}
	if unverified.AutoApproved || unverified.Request.Status != "pending" {
		t.Fatalf("unverified TMDB ID must wait for review: auto=%v status=%q", unverified.AutoApproved, unverified.Request.Status)
	}
}

func TestOwnerRequestUsesTheNameReleasesUse(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	svc := requests.NewService(dbm, movies.NewService(dbm), tv.NewService(dbm))
	svc.LookupTitle = func(_ context.Context, _ string, tmdbID int64) (string, int, bool, error) {
		if tmdbID == 238 {
			return "The Godfather", 1972, true, nil
		}
		return "", 0, false, errors.New("lookup unavailable")
	}
	owner := requests.Requester{UserID: 1, Username: "owner", Role: "owner", IsOwner: true}
	for id, want := range map[int64]string{238: "The Godfather", 240: "El Padrino"} {
		res, err := svc.SubmitWorkflow(ctx, owner, requests.CreateInput{MediaType: "movie", TMDBID: id, Title: "El Padrino", Year: 1972}, requests.Gates{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Request.Title != want || !res.AutoApproved {
			t.Errorf("request %d stored as %q (approved %v), want %q and approved", id, res.Request.Title, res.AutoApproved, want)
		}
	}
}

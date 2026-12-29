package requests_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestNoTMDBDuplicateGuardAndDeniedQuotaCredit(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	authSvc := auth.NewService(dbm, 0)
	mSvc := movies.NewService(dbm)
	tSvc := tv.NewService(dbm)
	reqSvc := requests.NewService(dbm, mSvc, tSvc)
	ctx := context.Background()

	u, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "member1", Password: "MemberPass123!", Role: "member", WeeklyQuota: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Duplicate open request without TMDBID is rejected case-insensitively.
	r1, err := reqSvc.Create(ctx, u.Username, requests.CreateInput{
		MediaType: "movie", TMDBID: 0, Title: "Inception", Year: 2010, UserID: u.ID, WeeklyQuota: 1,
	})
	if err != nil {
		t.Fatalf("first manual request: %v", err)
	}
	if _, err := reqSvc.Create(ctx, u.Username, requests.CreateInput{
		MediaType: "movie", TMDBID: 0, Title: "inception", Year: 2010, UserID: u.ID, WeeklyQuota: 1,
	}); !errors.Is(err, requests.ErrDuplicateRequest) {
		t.Fatalf("expected ErrDuplicateRequest for case-insensitive no-TMDB duplicate, got %v", err)
	}

	// 2. While r1 is pending, quota=1 blocks another movie.
	if _, err := reqSvc.Create(ctx, u.Username, requests.CreateInput{
		MediaType: "movie", TMDBID: 27205, Title: "Interstellar", Year: 2014, UserID: u.ID, WeeklyQuota: 1,
	}); !errors.Is(err, requests.ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded while r1 pending, got %v", err)
	}
	if got := authSvc.WeeklyUsage(ctx, u.ID, u.Username); got != 1 {
		t.Fatalf("expected WeeklyUsage=1 while pending, got %d", got)
	}

	// 3. Denying r1 refunds the user's weekly quota slot across both requests.Service and auth.Service!
	if _, err := reqSvc.Deny(ctx, r1.ID); err != nil {
		t.Fatalf("Deny r1: %v", err)
	}
	if got := authSvc.WeeklyUsage(ctx, u.ID, u.Username); got != 0 {
		t.Fatalf("expected WeeklyUsage=0 after denial, got %d", got)
	}
	users, err := authSvc.ListUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, hu := range users {
		if hu.ID == u.ID && hu.UsedThisWeek != 0 {
			t.Fatalf("expected ListUsers UsedThisWeek=0 after denial, got %d", hu.UsedThisWeek)
		}
	}
	if _, err := reqSvc.Create(ctx, u.Username, requests.CreateInput{
		MediaType: "movie", TMDBID: 27205, Title: "Interstellar", Year: 2014, UserID: u.ID, WeeklyQuota: 1,
	}); err != nil {
		t.Fatalf("expected new request to succeed after denied request freed quota, got %v", err)
	}
}

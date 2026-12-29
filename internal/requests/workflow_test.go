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

func newWorkflowService(t *testing.T) *requests.Service {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return requests.NewService(dbm, movies.NewService(dbm), tv.NewService(dbm))
}

func TestSubmitWorkflowGatesFailClosed(t *testing.T) {
	svc := newWorkflowService(t)
	ctx := context.Background()
	member := requests.Requester{UserID: 2, Username: "m", Role: "member"}
	in := requests.CreateInput{MediaType: "movie", TMDBID: 10, Title: "Gated", Year: 2020}

	off := requests.Gates{MemberRequestsEnabled: func(context.Context) bool { return false }}
	if _, err := svc.SubmitWorkflow(ctx, member, in, off); !errors.Is(err, requests.ErrMemberRequestsOff) {
		t.Fatalf("member requests off: err = %v", err)
	}
	owner := requests.Requester{UserID: 1, Username: "o", Role: "owner", IsOwner: true}
	if _, err := svc.SubmitWorkflow(ctx, owner, requests.CreateInput{MediaType: "movie", TMDBID: 11, Title: "Owner", Year: 2020}, off); err != nil {
		t.Fatalf("owners are not affected by the member switch: %v", err)
	}

	kid := requests.Requester{UserID: 3, Username: "k", Role: "kid"}
	if _, err := svc.SubmitWorkflow(ctx, kid, in, requests.Gates{}); !errors.Is(err, requests.ErrNotOnAllowlist) {
		t.Fatalf("kid without an allowlist source: err = %v", err)
	}

	broken := requests.Gates{GlobalBlock: func(context.Context, int64, string, string) (bool, error) {
		return false, errors.New("database is locked")
	}}
	if _, err := svc.SubmitWorkflow(ctx, member, in, broken); !errors.Is(err, requests.ErrBlockCheckFailed) {
		t.Fatalf("blacklist lookup failure: err = %v", err)
	}

	var seenType string
	normalize := requests.Gates{GlobalBlock: func(_ context.Context, _ int64, _ string, mt string) (bool, error) {
		seenType = mt
		return false, nil
	}}
	if _, err := svc.SubmitWorkflow(ctx, member, requests.CreateInput{MediaType: " TV ", TMDBID: 12, Title: "Show", Year: 2020}, normalize); err != nil {
		t.Fatal(err)
	}
	if seenType != "tv" {
		t.Fatalf("blacklist saw media type %q, want the normalized type", seenType)
	}
}

func TestSubmitWorkflowAppliesScopeRulesAndQuotaPeriod(t *testing.T) {
	svc := newWorkflowService(t)
	ctx := context.Background()
	no := false
	if _, err := svc.SaveOptions(ctx, requests.OptionsPatch{AllowTVAllSeasons: &no}); err != nil {
		t.Fatal(err)
	}
	member := requests.Requester{UserID: 2, Username: "m", Role: "member", WeeklyQuota: 1, QuotaPeriod: "daily"}
	_, err := svc.SubmitWorkflow(ctx, member, requests.CreateInput{MediaType: "tv", TMDBID: 20, Title: "Whole Show"}, requests.Gates{})
	var policy *requests.PolicyError
	if !errors.As(err, &policy) {
		t.Fatalf("whole-show request with whole-show requests off: err = %v, want PolicyError", err)
	}

	res, err := svc.SubmitWorkflow(ctx, member, requests.CreateInput{MediaType: "movie", TMDBID: 21, Title: "First"}, requests.Gates{})
	if err != nil {
		t.Fatal(err)
	}
	if res.AutoApproved || res.Request.Status != "pending" || res.Decision.QuotaPeriod != "daily" || res.Decision.WeeklyQuota != 1 {
		t.Fatalf("first member request = %+v", res)
	}
	if _, err := svc.SubmitWorkflow(ctx, member, requests.CreateInput{MediaType: "movie", TMDBID: 22, Title: "Second"}, requests.Gates{}); !errors.Is(err, requests.ErrQuotaExceeded) {
		t.Fatalf("second request inside the daily window: err = %v, want ErrQuotaExceeded", err)
	}
}

func TestApplySubmissionDecisionMatchesSubmitWorkflow(t *testing.T) {
	svc := newWorkflowService(t)
	ctx := context.Background()
	no := false
	if _, err := svc.SaveOptions(ctx, requests.OptionsPatch{OverrideRules: &[]requests.OverrideRule{
		{ID: "m", Name: "Review movies", Enabled: true, MediaType: "movie", Role: "member", AutoApprove: &no},
	}}); err != nil {
		t.Fatal(err)
	}
	member := requests.Requester{UserID: 2, Username: "m", Role: "member", AutoApprove: true}
	created, err := svc.Create(ctx, "m", requests.CreateInput{MediaType: "movie", TMDBID: 30, Title: "Direct", UserID: 2})
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.ApplySubmissionDecision(ctx, member, created)
	if err != nil {
		t.Fatal(err)
	}
	if res.AutoApproved || res.Request.Status != "pending" || res.Decision.MatchedRuleName != "Review movies" {
		t.Fatalf("override rule ignored: %+v", res)
	}
}

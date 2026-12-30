package requests_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

func openTestRequests(t *testing.T) (*requests.Service, *movies.Service) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	mSvc := movies.NewService(dbm)
	tSvc := tv.NewService(dbm)
	return requests.NewService(dbm, mSvc, tSvc), mSvc
}

func intP(v int) *int       { return &v }
func strP(v string) *string { return &v }
func boolP(v bool) *bool    { return &v }

func TestDefaultOptionsAndValidation(t *testing.T) {
	svc, _ := openTestRequests(t)
	ctx := context.Background()

	def, err := svc.Options(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if def.DefaultWeeklyQuota != 5 || def.AutoApproveMembers || def.DefaultMovieProfile != "any" || def.Add4KSlotOnApprove || !def.AutoAddOnApprove {
		t.Fatalf("unexpected default options: %+v", def)
	}

	if _, err := svc.SaveOptions(ctx, requests.OptionsPatch{}); !errors.Is(err, requests.ErrEmptyOptPatch) {
		t.Fatalf("expected ErrEmptyOptPatch, got %v", err)
	}
	if _, err := svc.SaveOptions(ctx, requests.OptionsPatch{DefaultWeeklyQuota: intP(-1)}); err == nil {
		t.Fatalf("expected quota -1 rejected")
	}
	if _, err := svc.SaveOptions(ctx, requests.OptionsPatch{DefaultWeeklyQuota: intP(101)}); err == nil {
		t.Fatalf("expected quota 101 rejected")
	}
	if _, err := svc.SaveOptions(ctx, requests.OptionsPatch{DefaultMovieProfile: strP("nope")}); err == nil {
		t.Fatalf("expected unknown profile rejected")
	}

	saved, err := svc.SaveOptions(ctx, requests.OptionsPatch{
		DefaultWeeklyQuota: intP(8),
		AutoApproveMembers: boolP(true),
		Add4KSlotOnApprove: boolP(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.DefaultWeeklyQuota != 8 || !saved.AutoApproveMembers || !saved.Add4KSlotOnApprove {
		t.Fatalf("unexpected saved options: %+v", saved)
	}
}

func TestApproveWithProfile4KSlotAutoAddAndDoubleApproveGuard(t *testing.T) {
	svc, mSvc := openTestRequests(t)
	ctx := context.Background()

	// 1. Default 1080p-direct, no 4K slot -> exactly 1 slot (1080p-direct)
	r1, err := svc.Create(ctx, "alice", requests.CreateInput{MediaType: "movie", TMDBID: 1001, Title: "Single Slot Film", Year: 2026})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApproveWith(ctx, r1.ID, requests.DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	// Second approve MUST return ErrNotPending!
	if _, err := svc.ApproveWith(ctx, r1.ID, requests.DefaultOptions()); !errors.Is(err, requests.ErrNotPending) {
		t.Fatalf("expected ErrNotPending on double approve, got %v", err)
	}
	movs, _ := mSvc.ListMovies(ctx)
	if len(movs) != 1 || len(movs[0].Slots) != 1 || movs[0].Slots[0].Profile != "any" {
		t.Fatalf("expected 1 slot [any], got %+v", movs)
	}

	// 2. Add4KSlotOnApprove=true -> 2 slots [1080p-direct, 2160p-dv-remux]
	r2, _ := svc.Create(ctx, "alice", requests.CreateInput{MediaType: "movie", TMDBID: 1002, Title: "Dual Slot Film", Year: 2026})
	opts4K := requests.DefaultOptions()
	opts4K.Add4KSlotOnApprove = true
	if _, err := svc.ApproveWith(ctx, r2.ID, opts4K); err != nil {
		t.Fatal(err)
	}
	movs, _ = mSvc.ListMovies(ctx)
	var dual *movies.Movie
	for i := range movs {
		if movs[i].Title == "Dual Slot Film" {
			dual = &movs[i]
		}
	}
	if dual == nil || len(dual.Slots) != 2 {
		t.Fatalf("expected 2 slots for Dual Slot Film, got %+v", dual)
	}

	// 3. AutoAddOnApprove=false -> approved without creating a title row
	r3, _ := svc.Create(ctx, "alice", requests.CreateInput{MediaType: "movie", TMDBID: 1003, Title: "Manual Only Film", Year: 2026})
	optsNoAdd := requests.DefaultOptions()
	optsNoAdd.AutoAddOnApprove = false
	res3, err := svc.ApproveWith(ctx, r3.ID, optsNoAdd)
	if err != nil || res3.Status != "approved" {
		t.Fatalf("expected approved with AutoAddOnApprove=false, got %+v err=%v", res3, err)
	}
	movs, _ = mSvc.ListMovies(ctx)
	for _, m := range movs {
		if m.Title == "Manual Only Film" {
			t.Fatalf("AutoAddOnApprove=false should not add movie to library")
		}
	}
}

func TestApproveConcurrentDenyGuardAndQuotaDuplicates(t *testing.T) {
	svc, mSvc := openTestRequests(t)
	ctx := context.Background()

	// 1. Concurrent ApproveWith on the same pending request: exactly 1 succeeds, 1 gets ErrNotPending, 1 movie added.
	req, err := svc.Create(ctx, "bob", requests.CreateInput{
		MediaType: "movie", TMDBID: 5501, Title: "Concurrent Film", Year: 2026, UserID: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = svc.ApproveWith(ctx, req.ID, requests.DefaultOptions())
		}(i)
	}
	wg.Wait()
	nilCount, conflictCount := 0, 0
	for _, e := range errs {
		if e == nil {
			nilCount++
		} else if errors.Is(e, requests.ErrNotPending) {
			conflictCount++
		} else {
			t.Fatalf("unexpected concurrent approve error: %v", e)
		}
	}
	if nilCount != 1 || conflictCount != 1 {
		t.Fatalf("expected 1 success + 1 ErrNotPending, got errs=%v", errs)
	}
	movs, _ := mSvc.ListMovies(ctx)
	if len(movs) != 1 {
		t.Fatalf("expected exactly 1 movie created, got %d", len(movs))
	}

	// 2. Deny status guard: approved -> ErrNotPending; missing -> ErrNotFound; pending -> denied.
	if _, err := svc.Deny(ctx, req.ID); !errors.Is(err, requests.ErrNotPending) {
		t.Fatalf("expected ErrNotPending denying approved request, got %v", err)
	}
	if _, err := svc.Deny(ctx, 999999); !errors.Is(err, requests.ErrNotFound) {
		t.Fatalf("expected ErrNotFound denying missing request, got %v", err)
	}

	// 3. Duplicate open TMDB ID guard + re-request allowed once denied.
	dupReq, err := svc.Create(ctx, "bob", requests.CreateInput{
		MediaType: "movie", TMDBID: 5502, Title: "Dup Film", Year: 2026, UserID: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, "bob", requests.CreateInput{
		MediaType: "movie", TMDBID: 5502, Title: "Dup Film", Year: 2026, UserID: 10,
	}); !errors.Is(err, requests.ErrDuplicateRequest) {
		t.Fatalf("expected ErrDuplicateRequest for open tmdb_id, got %v", err)
	}
	if denied, err := svc.Deny(ctx, dupReq.ID); err != nil || denied.Status != "denied" {
		t.Fatalf("expected pending request denied, got %+v err=%v", denied, err)
	}
	if _, err := svc.Create(ctx, "bob", requests.CreateInput{
		MediaType: "movie", TMDBID: 5502, Title: "Dup Film", Year: 2026, UserID: 10,
	}); err != nil {
		t.Fatalf("expected re-request allowed after denial, got %v", err)
	}

	// 4. Atomic weekly quota enforcement under parallel Create calls (quota=2, 5 goroutines -> 2 ok, 3 ErrQuotaExceeded).
	var qwg sync.WaitGroup
	qErrs := make([]error, 5)
	for i := 0; i < 5; i++ {
		qwg.Add(1)
		go func(idx int) {
			defer qwg.Done()
			_, qErrs[idx] = svc.Create(ctx, "carol", requests.CreateInput{
				MediaType:   "movie",
				TMDBID:      int64(7000 + idx),
				Title:       "Quota Film",
				Year:        2026,
				UserID:      20,
				WeeklyQuota: 2,
			})
		}(i)
	}
	qwg.Wait()
	okCnt, quotaCnt := 0, 0
	for _, e := range qErrs {
		if e == nil {
			okCnt++
		} else if errors.Is(e, requests.ErrQuotaExceeded) {
			quotaCnt++
		} else {
			t.Fatalf("unexpected quota error: %v", e)
		}
	}
	if okCnt != 2 || quotaCnt != 3 {
		t.Fatalf("expected 2 created + 3 ErrQuotaExceeded, got ok=%d quota=%d errs=%v", okCnt, quotaCnt, qErrs)
	}
}

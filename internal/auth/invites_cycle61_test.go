package auth_test

import (
	"context"
	"encoding/base32"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
)

func newCycle61Auth(t *testing.T) (*auth.Service, int64) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	svc := auth.NewService(dbm, 168)
	owner, err := svc.CreateOwner(context.Background(), "admin", "OwnerPass123!")
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	return svc, owner.ID
}

// A 1-use invite redeemed by many parallel signups must create exactly one account.
func TestCycle61InviteSingleUseConcurrentRedeem(t *testing.T) {
	svc, ownerID := newCycle61Auth(t)
	ctx := context.Background()
	res, err := svc.CreateInvite(ctx, ownerID, auth.CreateInviteInput{Role: "member", MaxUses: 1})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}

	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = svc.AcceptInvite(ctx, auth.AcceptInviteInput{
				Code: res.Code, Username: fmt.Sprintf("racer%d", i), Password: "Str0ngPassw0rd!",
			})
		}(i)
	}
	wg.Wait()

	ok := 0
	for _, e := range errs {
		switch {
		case e == nil:
			ok++
		case errors.Is(e, auth.ErrInviteInvalid):
		default:
			t.Fatalf("unexpected error: %v", e)
		}
	}
	if ok != 1 {
		t.Fatalf("1-use invite redeemed %d times under concurrency, want exactly 1", ok)
	}
	if _, err := svc.LookupInvite(ctx, res.Code); !errors.Is(err, auth.ErrInviteInvalid) {
		t.Fatalf("spent invite must no longer look up, got %v", err)
	}
}

func TestCycle61InviteRejectsWeakAndOverlongPasswords(t *testing.T) {
	svc, ownerID := newCycle61Auth(t)
	ctx := context.Background()
	res, err := svc.CreateInvite(ctx, ownerID, auth.CreateInviteInput{Role: "member", MaxUses: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AcceptInvite(ctx, auth.AcceptInviteInput{Code: res.Code, Username: "shorty", Password: "1234567"}); !errors.Is(err, auth.ErrWeakPassword) {
		t.Fatalf("7-char password: want ErrWeakPassword, got %v", err)
	}
	long := make([]byte, 73)
	for i := range long {
		long[i] = 'a'
	}
	if _, err := svc.AcceptInvite(ctx, auth.AcceptInviteInput{Code: res.Code, Username: "longy", Password: string(long)}); !errors.Is(err, auth.ErrPasswordTooLong) {
		t.Fatalf("73-byte password: want ErrPasswordTooLong, got %v", err)
	}
	// Rejected attempts must not burn uses: the invite still previews as valid.
	if _, err := svc.LookupInvite(ctx, res.Code); err != nil {
		t.Fatalf("rejected signups must not consume the invite: %v", err)
	}
}

func TestCycle61ValidateTOTPConstantTimeStillAccepts(t *testing.T) {
	key := []byte("12345678901234567890")
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(key)
	now := time.Unix(1_700_000_000, 0)
	code := auth.ComputeTOTP(key, now.Unix()/30)
	if !auth.ValidateTOTP(secret, code, now) {
		t.Fatal("current-step code must validate")
	}
	if !auth.ValidateTOTP(secret, auth.ComputeTOTP(key, now.Unix()/30-1), now) {
		t.Fatal("previous-step code must validate (skew tolerance)")
	}
	if auth.ValidateTOTP(secret, auth.ComputeTOTP(key, now.Unix()/30+5), now) {
		t.Fatal("far-future code must not validate")
	}
	if auth.ValidateTOTP(secret, code[:5], now) {
		t.Fatal("short code must not validate")
	}
}

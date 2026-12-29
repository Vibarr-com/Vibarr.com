package auth

import (
	"errors"
	"fmt"
	"testing"
)

func TestMultiUseInviteWithEmailCanBeUsedByEveryJoiner(t *testing.T) {
	f := newPasskeyFixture(t)
	inv, err := f.svc.CreateInvite(f.ctx, f.owner.ID, CreateInviteInput{Role: "member", Email: "family@example.com", MaxUses: 3, ExpiresHours: 24})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	emails := map[int]string{}
	for i := 1; i <= 3; i++ {
		u, err := f.svc.AcceptInvite(f.ctx, AcceptInviteInput{Code: inv.Code, Username: fmt.Sprintf("joiner%d", i), Password: fmt.Sprintf("JoinerPassword!%d", i), Email: fmt.Sprintf("joiner%d@example.com", i)})
		if err != nil {
			t.Fatalf("use %d of a 3-use invite failed: %v", i, err)
		}
		emails[i] = u.Email
	}
	for i, got := range emails {
		if want := fmt.Sprintf("joiner%d@example.com", i); got != want {
			t.Fatalf("joiner %d got email %q, want the one they typed (%q)", i, got, want)
		}
	}
	if _, err := f.svc.AcceptInvite(f.ctx, AcceptInviteInput{Code: inv.Code, Username: "joiner4", Password: "JoinerPassword!4"}); !errors.Is(err, ErrInviteInvalid) {
		t.Fatalf("fourth use of a 3-use invite: err=%v, want ErrInviteInvalid", err)
	}
}

func TestSingleUseInviteStillForcesItsEmail(t *testing.T) {
	f := newPasskeyFixture(t)
	inv, err := f.svc.CreateInvite(f.ctx, f.owner.ID, CreateInviteInput{Role: "member", Email: "invited@example.com", MaxUses: 1, ExpiresHours: 24})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	u, err := f.svc.AcceptInvite(f.ctx, AcceptInviteInput{Code: inv.Code, Username: "solo", Password: "JoinerPassword!1", Email: "other@example.com"})
	if err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
	if u.Email != "invited@example.com" {
		t.Fatalf("single-use emailed invite gave email %q, want the invited address", u.Email)
	}
}

package auth

import (
	"testing"

	pt "github.com/vibarr/vibarr/internal/auth/passkeytest"
)

func TestDeletePasskeyEndsOtherSessionsOfThatAccountOnly(t *testing.T) {
	f := newPasskeyFixture(t)
	pk := f.mustRegister(f.member, pt.New(t, pt.ES256), "Lost phone")
	keep := f.session(f.member)
	other, err := f.svc.CreateSession(f.ctx, f.member.ID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	ownerToken := f.session(f.owner)

	_, signedOut, err := f.svc.DeletePasskey(f.ctx, f.member.ID, pk.ID, keep)
	if err != nil {
		t.Fatalf("DeletePasskey: %v", err)
	}
	if signedOut != 1 {
		t.Fatalf("signed out %d sessions, want 1", signedOut)
	}
	if _, err := f.svc.VerifySession(f.ctx, other); err == nil {
		t.Fatal("the account's other session survived the passkey removal")
	}
	if _, err := f.svc.VerifySession(f.ctx, keep); err != nil {
		t.Fatalf("the session that removed the passkey was signed out: %v", err)
	}
	if _, err := f.svc.VerifySession(f.ctx, ownerToken); err != nil {
		t.Fatalf("another account's session was signed out: %v", err)
	}

	// A removal that is refused changes nothing.
	if _, _, err := f.svc.DeletePasskey(f.ctx, f.owner.ID, pk.ID, ownerToken); err == nil {
		t.Fatal("removing a passkey that is gone succeeded")
	}
	if _, err := f.svc.VerifySession(f.ctx, keep); err != nil {
		t.Fatalf("a refused removal signed a session out: %v", err)
	}
}

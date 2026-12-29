package auth_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/connect"
)

// A pairing code that was waiting to be scanned must stop working once the account's password is
// changed or reset, the same as the devices that were already paired.
func TestPasswordChangeCancelsWaitingPairingCodes(t *testing.T) {
	svc, _, dbm := newRevokeTestService(t)
	ctx := context.Background()
	pair := connect.NewService(dbm)
	owner, err := svc.CreateOwner(ctx, "owner", "OriginalPass123!")
	if err != nil {
		t.Fatal(err)
	}
	member, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "member", Password: "MemberPass123!", Role: "member"})
	if err != nil {
		t.Fatal(err)
	}
	start := func(userID int64) string {
		t.Helper()
		qr, err := pair.CreateQRPairPass(ctx, userID, "sid", "Home", "https://media.example.com")
		if err != nil {
			t.Fatal(err)
		}
		return qr.Code
	}
	refused := func(what, code string) {
		t.Helper()
		if _, err := pair.RedeemQRPairPass(ctx, code, "Phone", "apple", "1.0", ""); !errors.Is(err, connect.ErrInvalidCode) {
			t.Fatalf("%s: redeeming the earlier pairing code gave err = %v, want it refused", what, err)
		}
	}

	ownerCode, memberCode := start(owner.ID), start(member.ID)
	if _, _, err := svc.ChangePassword(ctx, owner.ID, "OriginalPass123!", "AnotherPass123!", ""); err != nil {
		t.Fatal(err)
	}
	refused("after a password change", ownerCode)

	if err := svc.SetHouseholdPassword(ctx, member.ID, "MemberNewPass123!"); err != nil {
		t.Fatal(err)
	}
	refused("after an owner set a new password", memberCode)

	ownerCode = start(owner.ID)
	if _, err := svc.ResetOwnerAccess(ctx, "RecoveredPass123!"); err != nil {
		t.Fatal(err)
	}
	refused("after an owner reset", ownerCode)

	// Another account's waiting code is left alone.
	memberCode = start(member.ID)
	if _, _, err := svc.ChangePassword(ctx, owner.ID, "RecoveredPass123!", "YetAnotherPass123!", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := pair.RedeemQRPairPass(ctx, memberCode, "Phone", "apple", "1.0", ""); err != nil {
		t.Fatalf("another account's pairing code stopped working: %v", err)
	}
}

func TestDisableExpireOrKidCancelsWaitingPairingCodes(t *testing.T) {
	svc, _, dbm := newRevokeTestService(t)
	ctx := context.Background()
	pair := connect.NewService(dbm)
	if _, err := svc.CreateOwner(ctx, "owner", "OriginalPass123!"); err != nil {
		t.Fatal(err)
	}
	member, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "member", Password: "MemberPass123!", Role: "member"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "other", Password: "OtherPass123!", Role: "member"})
	if err != nil {
		t.Fatal(err)
	}
	start := func(userID int64) string {
		t.Helper()
		qr, err := pair.CreateQRPairPass(ctx, userID, "sid", "Home", "https://media.example.com")
		if err != nil {
			t.Fatal(err)
		}
		return qr.Code
	}
	refused := func(what, code string) {
		t.Helper()
		if _, err := pair.RedeemQRPairPass(ctx, code, "Phone", "apple", "1.0", ""); !errors.Is(err, connect.ErrInvalidCode) {
			t.Fatalf("%s: redeeming the earlier pairing code gave err = %v, want it refused", what, err)
		}
	}

	// Disabling an account cancels its waiting pairing codes.
	disTrue, disFalse := true, false
	code := start(member.ID)
	otherCode := start(other.ID)
	if err := svc.UpdateHouseholdUser(ctx, member.ID, auth.UpdateUserInput{Disabled: &disTrue}); err != nil {
		t.Fatal(err)
	}
	refused("after disabling account", code)
	if _, err := pair.RedeemQRPairPass(ctx, otherCode, "Phone", "apple", "1.0", ""); err != nil {
		t.Fatalf("another account's pairing code stopped working: %v", err)
	}

	// Re-enable, then expire the account: waiting pairing code must be cancelled.
	if err := svc.UpdateHouseholdUser(ctx, member.ID, auth.UpdateUserInput{Disabled: &disFalse}); err != nil {
		t.Fatal(err)
	}
	code = start(member.ID)
	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	if err := svc.UpdateHouseholdUser(ctx, member.ID, auth.UpdateUserInput{ExpiresAt: &past}); err != nil {
		t.Fatal(err)
	}
	refused("after expiring account", code)

	// Clear expiry, then demote to kid: waiting pairing code must be cancelled.
	empty := ""
	if err := svc.UpdateHouseholdUser(ctx, member.ID, auth.UpdateUserInput{ExpiresAt: &empty}); err != nil {
		t.Fatal(err)
	}
	code = start(member.ID)
	kidRole := "kid"
	if err := svc.UpdateHouseholdUser(ctx, member.ID, auth.UpdateUserInput{Role: &kidRole}); err != nil {
		t.Fatal(err)
	}
	refused("after changing role to kid", code)
}

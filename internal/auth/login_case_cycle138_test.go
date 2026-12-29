package auth

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCaseInsensitiveLoginDisabledGuardAndPasswordLimit_Cycle138(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, 24)

	// 1. Passwords >72 bytes return ErrPasswordTooLong cleanly on CreateOwner and CreateHouseholdUser.
	longPW := strings.Repeat("a", 73)
	if _, err := svc.CreateOwner(ctx, "AdminUser", longPW); !errors.Is(err, ErrPasswordTooLong) {
		t.Fatalf("CreateOwner >72 bytes = %v, want ErrPasswordTooLong", err)
	}

	if _, err := svc.CreateOwner(ctx, "AdminUser", "StrongPass123!"); err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	if _, err := svc.CreateHouseholdUser(ctx, CreateUserInput{
		Username: "AliceMember",
		Password: longPW,
		Role:     "member",
	}); !errors.Is(err, ErrPasswordTooLong) {
		t.Fatalf("CreateHouseholdUser >72 bytes = %v, want ErrPasswordTooLong", err)
	}

	member, err := svc.CreateHouseholdUser(ctx, CreateUserInput{
		Username: "AliceMember",
		Password: "MemberPass123!",
		Role:     "member",
	})
	if err != nil {
		t.Fatalf("CreateHouseholdUser: %v", err)
	}

	// 2. Case-insensitive login works on both Authenticate and AuthenticateWithTOTP.
	u1, err := svc.Authenticate(ctx, "alicemember", "MemberPass123!")
	if err != nil || u1.ID != member.ID || u1.Username != "AliceMember" {
		t.Fatalf("Authenticate case-insensitive = (%+v, %v), want member %d", u1, err, member.ID)
	}
	u2, need2FA, err := svc.AuthenticateWithTOTP(ctx, "ALICEMEMBER", "MemberPass123!", "")
	if err != nil || need2FA || u2.ID != member.ID {
		t.Fatalf("AuthenticateWithTOTP case-insensitive = (%+v, %v, %v), want member %d", u2, need2FA, err, member.ID)
	}

	// 3. Disabling the user blocks BOTH Authenticate and AuthenticateWithTOTP.
	disabled := true
	if err := svc.UpdateHouseholdUser(ctx, member.ID, UpdateUserInput{Disabled: &disabled}); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	if _, err := svc.Authenticate(ctx, "AliceMember", "MemberPass123!"); !errors.Is(err, ErrInvalidCreds) {
		t.Fatalf("Authenticate disabled user = %v, want ErrInvalidCreds", err)
	}
	if _, _, err := svc.AuthenticateWithTOTP(ctx, "AliceMember", "MemberPass123!", ""); !errors.Is(err, ErrInvalidCreds) {
		t.Fatalf("AuthenticateWithTOTP disabled user = %v, want ErrInvalidCreds", err)
	}
}

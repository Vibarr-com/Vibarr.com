package auth

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestSetHouseholdPasswordRevokesAPIKeys(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, 24)
	if _, err := svc.CreateOwner(ctx, "owner", "OwnerPass123!"); err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	member, err := svc.CreateHouseholdUser(ctx, CreateUserInput{
		Username: "alice",
		Password: "MemberPass123!",
		Role:     "member",
	})
	if err != nil {
		t.Fatalf("CreateHouseholdUser: %v", err)
	}
	_, rawKey, err := svc.CreateAPIKey(ctx, member.ID, "alice-key", []string{ScopeRead})
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	if _, err := svc.VerifyAPIKey(ctx, rawKey); err != nil {
		t.Fatalf("key should work before password reset: %v", err)
	}

	if err := svc.SetHouseholdPassword(ctx, member.ID, "NewMemberPass456!"); err != nil {
		t.Fatalf("SetHouseholdPassword: %v", err)
	}
	if _, err := svc.VerifyAPIKey(ctx, rawKey); err == nil {
		t.Fatalf("expected member API keys to be revoked after household password reset")
	}
}

func TestAuthenticateWithTOTPFailsClosedWhenSecretMissing(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, 24)
	owner, err := svc.CreateOwner(ctx, "owner", "OwnerPass123!")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate corrupted/empty secret while totp_enabled = 1.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE users SET totp_enabled = 1, totp_secret = '' WHERE id = ?", owner.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if u, need2FA, err := svc.AuthenticateWithTOTP(ctx, "owner", "OwnerPass123!", ""); err == nil || u != nil || !need2FA {
		t.Fatalf("expected fail-closed 2FA rejection when totp_enabled=1 and secret is empty, got u=%v need2FA=%v err=%v", u, need2FA, err)
	}
}

func TestNormalizeCeremonyClientFoldsIPv6ToSlash64(t *testing.T) {
	a := normalizeCeremonyClient("2001:db8:abcd:1234::1")
	b := normalizeCeremonyClient("2001:db8:abcd:1234:dead:beef:cafe:9999")
	c := normalizeCeremonyClient("2001:db8:abcd:1235::1")
	if a != b || a != "2001:db8:abcd:1234::/64" {
		t.Fatalf("expected same /64 bucket for same IPv6 subnet, got a=%q b=%q", a, b)
	}
	if a == c {
		t.Fatalf("different /64 subnets must not collide: a=%q c=%q", a, c)
	}
}

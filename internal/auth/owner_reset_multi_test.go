package auth_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestOwnerResetDisablesAndRevokesAdditionalOwners(t *testing.T) {
	svc, dir, dbm := newRevokeTestService(t)
	enableOwnerResetFile(t, dbm)
	ctx := context.Background()

	primary, err := svc.CreateOwner(ctx, "primary", "PrimaryPass123!")
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "secondowner",
		Password: "SecondPass123!",
		Role:     "owner",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Even if an attacker disabled the primary owner, offline reset must recover the primary owner
	// and lock out the secondary owner along with all of its sessions, API keys, and passkeys.
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE users SET disabled = 1 WHERE id = ?", primary.ID); err != nil {
		t.Fatal(err)
	}
	secondSess, err := svc.CreateSession(ctx, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, secondKey, err := svc.CreateAPIKey(ctx, second.ID, "backdoor", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) error { _, err := dbm.Main.ExecContext(ctx, q, args...); return err }
	addTestPasskey(t, svc, exec, second.ID, "cred-second-owner-0001")

	if err := os.WriteFile(filepath.Join(dir, "reset-owner-password"), []byte("RecoveredPrimary123!\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := svc.ConsumeOwnerResetFile(ctx, dir)
	if !out.Applied || out.Username != "primary" {
		t.Fatalf("expected primary owner reset, got %+v", out)
	}
	if _, err := svc.Authenticate(ctx, "primary", "RecoveredPrimary123!"); err != nil {
		t.Fatalf("primary owner cannot sign in after reset: %v", err)
	}
	if _, err := svc.Authenticate(ctx, "secondowner", "SecondPass123!"); err == nil {
		t.Fatal("secondary owner can still sign in after offline owner reset")
	}
	if _, err := svc.VerifySession(ctx, secondSess); err == nil {
		t.Fatal("secondary owner session still works after offline owner reset")
	}
	if _, err := svc.VerifyAPIKey(ctx, secondKey); err == nil {
		t.Fatal("secondary owner API key still works after offline owner reset")
	}
	var passkeyCount int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM passkeys WHERE user_id = ?", second.ID).Scan(&passkeyCount)
	if passkeyCount != 0 {
		t.Fatalf("secondary owner still has %d passkey(s) after reset", passkeyCount)
	}
	if !strings.Contains(out.Detail, "other owner") {
		t.Fatalf("result note should mention disabled other owner account(s): %s", out.Detail)
	}
}

package auth_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
)

func addTestPasskey(t *testing.T, _ *auth.Service, exec func(string, ...any) error, userID int64, cred string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := exec("INSERT INTO passkeys (user_id, credential_id, public_key, algorithm, sign_count, backup_eligible, backed_up, rp_id, origin, name, created_at) VALUES (?, ?, ?, -7, 0, 0, 0, 'vibarr.example.com', 'https://vibarr.example.com', 'device', ?)", userID, []byte(cred), []byte{1}, now); err != nil {
		t.Fatal(err)
	}
}

func enableOwnerResetFile(t *testing.T, dbm *db.Manager) {
	t.Helper()
	if _, err := dbm.Main.ExecContext(context.Background(),
		"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'owner_reset_file_enabled', 'true', '2026-01-01T00:00:00Z') "+
			"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json",
	); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerResetFileRevokesAPIKeysAndPasskeys(t *testing.T) {
	svc, dir, dbm := newRevokeTestService(t)
	enableOwnerResetFile(t, dbm)
	ctx := context.Background()
	owner, err := svc.CreateOwner(ctx, "owner", "OriginalPass123!")
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := svc.CreateAPIKey(ctx, owner.ID, "extra", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) error { _, err := dbm.Main.ExecContext(ctx, q, args...); return err }
	addTestPasskey(t, svc, exec, owner.ID, "cred-owner-0001")
	if err := os.WriteFile(filepath.Join(dir, "reset-owner-password"), []byte("BrandNewPass123!\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := svc.ConsumeOwnerResetFile(ctx, dir)
	if !out.Applied {
		t.Fatalf("reset not applied: %s", out.Detail)
	}
	if _, err := svc.VerifyAPIKey(ctx, key); err == nil {
		t.Fatal("API key still works after the owner reset")
	}
	var n int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM passkeys WHERE user_id = ?", owner.ID).Scan(&n)
	if n != 0 {
		t.Fatalf("%d passkeys left after the owner reset", n)
	}
	if !strings.Contains(out.Detail, "API key") || !strings.Contains(out.Detail, "passkey") {
		t.Fatalf("result note does not mention removed API keys and passkeys: %s", out.Detail)
	}
}

func TestSetHouseholdPasswordRemovesThatUsersPasskeys(t *testing.T) {
	svc, _, dbm := newRevokeTestService(t)
	ctx := context.Background()
	owner, _ := svc.CreateOwner(ctx, "owner", "OriginalPass123!")
	member, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "viewer", Password: "ViewerPass123!", Role: "member"})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) error { _, err := dbm.Main.ExecContext(ctx, q, args...); return err }
	addTestPasskey(t, svc, exec, member.ID, "cred-member-0001")
	addTestPasskey(t, svc, exec, owner.ID, "cred-owner-0002")
	if err := svc.SetHouseholdPassword(ctx, member.ID, "FreshViewerPass123!"); err != nil {
		t.Fatal(err)
	}
	var m, o int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM passkeys WHERE user_id = ?", member.ID).Scan(&m)
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM passkeys WHERE user_id = ?", owner.ID).Scan(&o)
	if m != 0 || o != 1 {
		t.Fatalf("passkeys after household reset: member=%d owner=%d, want 0 and 1", m, o)
	}
}

func newRevokeTestService(t *testing.T) (*auth.Service, string, *db.Manager) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return auth.NewService(dbm, 168), dir, dbm
}

func TestSignInCredentialCountsAfterPasswordChange(t *testing.T) {
	svc, _, dbm := newRevokeTestService(t)
	ctx := context.Background()
	owner, _ := svc.CreateOwner(ctx, "owner", "OriginalPass123!")
	if _, _, err := svc.CreateAPIKey(ctx, owner.ID, "app", []string{"read"}); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) error { _, err := dbm.Main.ExecContext(ctx, q, args...); return err }
	addTestPasskey(t, svc, exec, owner.ID, "cred-owner-0003")
	if _, _, err := svc.ChangePassword(ctx, owner.ID, "OriginalPass123!", "AnotherPass123!", ""); err != nil {
		t.Fatal(err)
	}
	keys, passkeys, err := svc.SignInCredentialCounts(ctx, owner.ID)
	if err != nil || keys != 1 || passkeys != 1 {
		t.Fatalf("counts = %d keys, %d passkeys, err %v; want 1, 1", keys, passkeys, err)
	}
}

// A member who lost both the password and the authenticator can only be helped by the owner, so
// the owner's new password must also switch that account's two-factor sign-in off.
func TestSetHouseholdPasswordTurnsOffThatUsersTwoFactor(t *testing.T) {
	svc, _, dbm := newRevokeTestService(t)
	ctx := context.Background()
	if _, err := svc.CreateOwner(ctx, "owner", "OriginalPass123!"); err != nil {
		t.Fatal(err)
	}
	member, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "viewer", Password: "ViewerPass123!", Role: "member"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE users SET totp_enabled = 1, totp_secret = 'lost-device', recovery_key_hash = 'lost-key' WHERE id = ?", member.ID); err != nil {
		t.Fatal(err)
	}
	if _, need2FA, _ := svc.AuthenticateWithTOTP(ctx, "viewer", "ViewerPass123!", ""); !need2FA {
		t.Fatal("setup: two-factor sign-in is not on")
	}
	if err := svc.SetHouseholdPassword(ctx, member.ID, "FreshViewerPass1!"); err != nil {
		t.Fatal(err)
	}
	u, need2FA, err := svc.AuthenticateWithTOTP(ctx, "viewer", "FreshViewerPass1!", "")
	if err != nil || need2FA {
		t.Fatalf("after the owner's reset the member still cannot sign in: need2FA=%v err=%v", need2FA, err)
	}
	if u.TOTPEnabled {
		t.Fatal("two-factor still reported on after the reset")
	}
	var secret, recovery string
	_ = dbm.Main.QueryRowContext(ctx, "SELECT totp_secret, recovery_key_hash FROM users WHERE id = ?", member.ID).Scan(&secret, &recovery)
	if secret != "" || recovery != "" {
		t.Fatalf("old authenticator secret or recovery key kept: %q %q", secret, recovery)
	}
}

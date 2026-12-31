package auth_test

import (
	"context"
	"encoding/base32"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
)

func newPasswordTestService(t *testing.T) (*auth.Service, string) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return auth.NewService(dbm, 168), dir
}

func TestChangePasswordNeedsCurrentPasswordAndSignsOutOtherSessions(t *testing.T) {
	svc, _ := newPasswordTestService(t)
	ctx := context.Background()
	owner, err := svc.CreateOwner(ctx, "admin", "OwnerPass123!")
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	here, _ := svc.CreateSession(ctx, owner.ID)
	elsewhere, _ := svc.CreateSession(ctx, owner.ID)

	if _, _, err := svc.ChangePassword(ctx, owner.ID, "not-the-password", "BrandNewPass456!", here); !errors.Is(err, auth.ErrWrongPassword) {
		t.Fatalf("wrong current password: expected ErrWrongPassword, got %v", err)
	}
	if _, _, err := svc.ChangePassword(ctx, owner.ID, "OwnerPass123!", "short", here); !errors.Is(err, auth.ErrWeakPassword) {
		t.Fatalf("short new password: expected ErrWeakPassword, got %v", err)
	}
	if _, _, err := svc.ChangePassword(ctx, owner.ID, "OwnerPass123!", "OwnerPass123!", here); !errors.Is(err, auth.ErrSamePassword) {
		t.Fatalf("unchanged password: expected ErrSamePassword, got %v", err)
	}
	if _, err := svc.VerifySession(ctx, elsewhere); err != nil {
		t.Fatalf("failed attempts must not sign anyone out: %v", err)
	}

	signedOut, _, err := svc.ChangePassword(ctx, owner.ID, "OwnerPass123!", "BrandNewPass456!", here)
	if err != nil || signedOut != 1 {
		t.Fatalf("ChangePassword: signedOut=%d err=%v", signedOut, err)
	}
	if _, err := svc.VerifySession(ctx, here); err != nil {
		t.Fatalf("the session that changed the password must stay signed in: %v", err)
	}
	if _, err := svc.VerifySession(ctx, elsewhere); err == nil {
		t.Fatalf("other sessions must be signed out after a password change")
	}
	if _, err := svc.Authenticate(ctx, "admin", "OwnerPass123!"); err == nil {
		t.Fatalf("old password still works")
	}
	if _, err := svc.Authenticate(ctx, "admin", "BrandNewPass456!"); err != nil {
		t.Fatalf("new password rejected: %v", err)
	}
}

func TestRevokeOtherSessionsKeepsOnlyTheCallersSession(t *testing.T) {
	svc, _ := newPasswordTestService(t)
	ctx := context.Background()
	owner, _ := svc.CreateOwner(ctx, "admin", "OwnerPass123!")
	member, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "viewer", Password: "ViewerPass123!", Role: "member"})
	if err != nil {
		t.Fatalf("CreateHouseholdUser: %v", err)
	}
	here, _ := svc.CreateSession(ctx, owner.ID)
	phone, _ := svc.CreateSession(ctx, owner.ID)
	tv, _ := svc.CreateSession(ctx, owner.ID)
	memberSession, _ := svc.CreateSession(ctx, member.ID)

	n, err := svc.RevokeOtherSessions(ctx, owner.ID, here)
	if err != nil || n != 2 {
		t.Fatalf("RevokeOtherSessions: n=%d err=%v", n, err)
	}
	if _, err := svc.VerifySession(ctx, here); err != nil {
		t.Fatalf("caller's session was signed out: %v", err)
	}
	for name, tok := range map[string]string{"phone": phone, "tv": tv} {
		if _, err := svc.VerifySession(ctx, tok); err == nil {
			t.Fatalf("%s session survived", name)
		}
	}
	if _, err := svc.VerifySession(ctx, memberSession); err != nil {
		t.Fatalf("another user's session must not be touched: %v", err)
	}
}

func TestSetHouseholdPasswordNeverTouchesAnOwner(t *testing.T) {
	svc, _ := newPasswordTestService(t)
	ctx := context.Background()
	owner, _ := svc.CreateOwner(ctx, "admin", "OwnerPass123!")
	kid, _ := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "kiddo", Password: "KiddoPass123!", Role: "kid"})
	kidSession, _ := svc.CreateSession(ctx, kid.ID)

	if err := svc.SetHouseholdPassword(ctx, owner.ID, "TakeoverPass123!"); !errors.Is(err, auth.ErrOwnerPasswordProtected) {
		t.Fatalf("setting an owner's password: expected ErrOwnerPasswordProtected, got %v", err)
	}
	if _, err := svc.Authenticate(ctx, "admin", "OwnerPass123!"); err != nil {
		t.Fatalf("owner password changed by the refused call: %v", err)
	}
	if err := svc.SetHouseholdPassword(ctx, kid.ID, "tiny"); !errors.Is(err, auth.ErrWeakPassword) {
		t.Fatalf("short password: expected ErrWeakPassword, got %v", err)
	}
	if err := svc.SetHouseholdPassword(ctx, kid.ID, "FreshKidPass123!"); err != nil {
		t.Fatalf("SetHouseholdPassword: %v", err)
	}
	if _, err := svc.VerifySession(ctx, kidSession); err == nil {
		t.Fatalf("the user's sessions must be signed out when the owner sets a new password")
	}
	if _, err := svc.Authenticate(ctx, "kiddo", "FreshKidPass123!"); err != nil {
		t.Fatalf("new password rejected: %v", err)
	}
}

func TestOwnerResetFileReplacesPasswordOnceAndIsDeleted(t *testing.T) {
	svc, dir, dbm := newRevokeTestService(t)
	enableOwnerResetFile(t, dbm)
	ctx := context.Background()
	owner, _ := svc.CreateOwner(ctx, "admin", "OwnerPass123!")
	secret, _, err := svc.SetupTOTP(ctx, owner.ID, owner.Username)
	if err != nil {
		t.Fatalf("SetupTOTP: %v", err)
	}
	rawKey, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err := svc.VerifyAndEnableTOTP(ctx, owner.ID, auth.ComputeTOTP(rawKey, time.Now().UTC().Unix()/30)); err != nil {
		t.Fatalf("VerifyAndEnableTOTP: %v", err)
	}
	if _, need2FA, _ := svc.AuthenticateWithTOTP(ctx, "admin", "OwnerPass123!", ""); !need2FA {
		t.Fatalf("two-factor sign-in should be required before the reset")
	}
	session, _ := svc.CreateSession(ctx, owner.ID)

	if out := svc.ConsumeOwnerResetFile(ctx, dir); out.Found {
		t.Fatalf("no file present, yet a reset was reported: %+v", out)
	}

	resetPath := filepath.Join(dir, "reset-owner-password.txt")
	if err := os.WriteFile(resetPath, []byte("\xef\xbb\xbfRecoveredPass789!\r\nignored second line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := svc.ConsumeOwnerResetFile(ctx, dir)
	if !out.Found || !out.Applied || out.Username != "admin" {
		t.Fatalf("reset not applied: %+v", out)
	}
	if _, err := os.Stat(resetPath); !os.IsNotExist(err) {
		t.Fatalf("reset file must be deleted after use, stat err=%v", err)
	}
	result, err := os.ReadFile(filepath.Join(dir, auth.OwnerResetResultFileName))
	if err != nil || strings.Contains(string(result), "RecoveredPass789!") || !strings.Contains(string(result), "admin") {
		t.Fatalf("result note missing or leaks the password: %q err=%v", result, err)
	}
	if _, err := svc.VerifySession(ctx, session); err == nil {
		t.Fatalf("existing sessions must be signed out by a reset")
	}
	if _, need2FA, err := svc.AuthenticateWithTOTP(ctx, "admin", "RecoveredPass789!", ""); err != nil || need2FA {
		t.Fatalf("sign-in with the reset password failed: need2FA=%v err=%v", need2FA, err)
	}
	if out := svc.ConsumeOwnerResetFile(ctx, dir); out.Found {
		t.Fatalf("a second start must not repeat the reset: %+v", out)
	}
}

func TestOwnerResetFileWithUnusablePasswordChangesNothing(t *testing.T) {
	svc, dir, dbm := newRevokeTestService(t)
	enableOwnerResetFile(t, dbm)
	ctx := context.Background()
	if _, err := svc.CreateOwner(ctx, "admin", "OwnerPass123!"); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]byte{
		"too short":  []byte("short\n"),
		"empty":      {},
		"oversized":  []byte(strings.Repeat("x", 5000)),
		"blank line": []byte("\nRealPassOnSecondLine1!\n"),
	}
	for name, content := range cases {
		resetPath := filepath.Join(dir, "reset-owner-password")
		if err := os.WriteFile(resetPath, content, 0o600); err != nil {
			t.Fatal(err)
		}
		out := svc.ConsumeOwnerResetFile(ctx, dir)
		if !out.Found || out.Applied {
			t.Fatalf("%s: expected found and not applied, got %+v", name, out)
		}
		if _, err := os.Stat(resetPath); !os.IsNotExist(err) {
			t.Fatalf("%s: an unusable reset file must still be deleted", name)
		}
		if _, err := svc.Authenticate(ctx, "admin", "OwnerPass123!"); err != nil {
			t.Fatalf("%s: owner password changed by an unusable file: %v", name, err)
		}
	}
}

func TestOwnerResetIgnoresAnythingThatIsNotARegularFile(t *testing.T) {
	svc, dir := newPasswordTestService(t)
	ctx := context.Background()
	if _, err := svc.CreateOwner(ctx, "admin", "OwnerPass123!"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "reset-owner-password"), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "elsewhere.txt")
	if err := os.WriteFile(target, []byte("LinkedPassword123!\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "reset-owner-password.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if out := svc.ConsumeOwnerResetFile(ctx, dir); out.Found {
		t.Fatalf("a folder or link must not count as a reset file: %+v", out)
	}
	if _, err := svc.Authenticate(ctx, "admin", "OwnerPass123!"); err != nil {
		t.Fatalf("owner password changed: %v", err)
	}
}

func TestOwnerResetBeforeSetupDoesNotCreateAnAccount(t *testing.T) {
	svc, dir, dbm := newRevokeTestService(t)
	enableOwnerResetFile(t, dbm)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(dir, "reset-owner-password"), []byte("SomePassword123!\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := svc.ConsumeOwnerResetFile(ctx, dir)
	if !out.Found || out.Applied {
		t.Fatalf("expected found and not applied before setup, got %+v", out)
	}
	if has, _ := svc.HasAnyUser(ctx); has {
		t.Fatalf("a reset file must never create an account")
	}
}

func TestConsumeOwnerResetFileRefusedByDefault(t *testing.T) {
	for _, tc := range []struct {
		name     string
		seedRow  bool
		rowValue string
	}{
		{name: "unset"},
		{name: "explicitly_false", seedRow: true, rowValue: "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, dir, dbm := newRevokeTestService(t)
			ctx := context.Background()
			if tc.seedRow {
				if _, err := dbm.Main.ExecContext(ctx,
					"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'owner_reset_file_enabled', ?, '2026-01-01T00:00:00Z')",
					tc.rowValue,
				); err != nil {
					t.Fatal(err)
				}
			}
			owner, err := svc.CreateOwner(ctx, "admin", "OwnerPass123!")
			if err != nil {
				t.Fatalf("CreateOwner: %v", err)
			}
			secret, _, err := svc.SetupTOTP(ctx, owner.ID, owner.Username)
			if err != nil {
				t.Fatalf("SetupTOTP: %v", err)
			}
			rawKey, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
			if err := svc.VerifyAndEnableTOTP(ctx, owner.ID, auth.ComputeTOTP(rawKey, time.Now().UTC().Unix()/30)); err != nil {
				t.Fatalf("VerifyAndEnableTOTP: %v", err)
			}
			session, err := svc.CreateSession(ctx, owner.ID)
			if err != nil {
				t.Fatalf("CreateSession: %v", err)
			}

			resetPath := filepath.Join(dir, "reset-owner-password")
			if err := os.WriteFile(resetPath, []byte("AttackerPass789!\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			out := svc.ConsumeOwnerResetFile(ctx, dir)
			if !out.Found || out.Applied {
				t.Fatalf("expected Found=true Applied=false, got %+v", out)
			}
			if _, err := os.Stat(resetPath); !os.IsNotExist(err) {
				t.Fatalf("reset file must be deleted even when disabled, stat err=%v", err)
			}
			result, err := os.ReadFile(filepath.Join(dir, auth.OwnerResetResultFileName))
			if err != nil || !strings.Contains(string(result), "permanently disabled") || strings.Contains(string(result), "AttackerPass789!") {
				t.Fatalf("unexpected result file: %q err=%v", result, err)
			}
			if _, err := svc.VerifySession(ctx, session); err != nil {
				t.Fatalf("existing session must stay intact: %v", err)
			}
			if _, need2FA, _ := svc.AuthenticateWithTOTP(ctx, "admin", "OwnerPass123!", ""); !need2FA {
				t.Fatalf("password and 2FA must remain untouched: need2FA=%v", need2FA)
			}
			if _, _, err := svc.AuthenticateWithTOTP(ctx, "admin", "AttackerPass789!", ""); err == nil {
				t.Fatal("refused reset file password must not work")
			}
		})
	}
}

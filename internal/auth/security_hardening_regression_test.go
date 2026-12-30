package auth

import (
	"context"
	"database/sql"
	"encoding/base32"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestConfirmIdentityRequiresTOTPWhen2FAEnabled(t *testing.T) {
	f := newPasskeyFixture(t)
	id := f.member.ID

	secret, _, err := f.svc.SetupTOTP(f.ctx, id, "alice")
	if err != nil {
		t.Fatal(err)
	}
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	step := time.Now().UTC().Unix() / 30
	if err := f.svc.VerifyAndEnableTOTP(f.ctx, id, ComputeTOTP(key, step-1)); err != nil {
		t.Fatalf("VerifyAndEnableTOTP: %v", err)
	}

	// Password alone must fail once 2FA is active.
	if err := f.svc.ConfirmIdentity(f.ctx, id, "alice-password-1", ""); !errors.Is(err, ErrPasskeyReconfirm) {
		t.Fatalf("password-only ConfirmIdentity with 2FA enabled = %v, want %v", err, ErrPasskeyReconfirm)
	}

	// Wrong password with valid TOTP code must fail without consuming the TOTP step.
	code := ComputeTOTP(key, step)
	if err := f.svc.ConfirmIdentity(f.ctx, id, "wrong-password", code); !errors.Is(err, ErrPasskeyReconfirm) {
		t.Fatalf("wrong password + valid TOTP = %v, want %v", err, ErrPasskeyReconfirm)
	}

	// Same fresh code succeeds when password is omitted or correct.
	if err := f.svc.ConfirmIdentity(f.ctx, id, "alice-password-1", code); err != nil {
		t.Fatalf("valid password + fresh TOTP refused: %v", err)
	}

	// Replaying the same code must fail.
	if err := f.svc.ConfirmIdentity(f.ctx, id, "alice-password-1", code); !errors.Is(err, ErrPasskeyReconfirm) {
		t.Fatalf("replayed TOTP = %v, want %v", err, ErrPasskeyReconfirm)
	}
}

func TestPasskeyLoginIPv6PrefixGroupingAndGlobalCapacityRefusal(t *testing.T) {
	f := newPasskeyFixture(t)

	// Two addresses in the same IPv6 /64 must share the per-client bucket (8 entries max).
	var firstCeremony string
	for i := 0; i < maxPasskeyCeremoniesPerClient+2; i++ {
		ip := fmt.Sprintf("2001:db8:abcd:1234::%x", i+1)
		opts, err := f.svc.BeginPasskeyLogin(ip, "browser-secret", testPasskeyRP)
		if err != nil {
			t.Fatalf("BeginPasskeyLogin %s: %v", ip, err)
		}
		if i == 0 {
			firstCeremony = opts.Ceremony
		}
	}
	if _, err := f.svc.passkeyCeremonies.take(firstCeremony, passkeyPurposeLogin, passkeyBinding("browser-secret")); !errors.Is(err, ErrPasskeyCeremony) {
		t.Fatalf("expected oldest challenge in same IPv6 /64 to be evicted, got err=%v", err)
	}

	// Fill the remaining global slots across distinct clients; once full, new clients must get ErrPasskeyBusy
	// instead of evicting an existing victim's challenge.
	victimOpts, err := f.svc.BeginPasskeyLogin("198.51.100.10", "victim-secret", testPasskeyRP)
	if err != nil {
		t.Fatalf("victim BeginPasskeyLogin: %v", err)
	}
	for i := 0; i < maxPasskeyCeremonies+20; i++ {
		clientIP := fmt.Sprintf("10.%d.%d.%d", (i/65536)%256, (i/256)%256, i%256)
		_, berr := f.svc.BeginPasskeyLogin(clientIP, "flood-secret", testPasskeyRP)
		if errors.Is(berr, ErrPasskeyBusy) {
			break
		}
		if berr != nil {
			t.Fatalf("unexpected error while filling store: %v", berr)
		}
		if i == maxPasskeyCeremonies+19 {
			t.Fatal("expected ErrPasskeyBusy once global ceremony store reached capacity")
		}
	}

	// Victim's challenge must still be intact.
	if _, err := f.svc.passkeyCeremonies.take(victimOpts.Ceremony, passkeyPurposeLogin, passkeyBinding("victim-secret")); err != nil {
		t.Fatalf("victim ceremony was evicted during flood: %v", err)
	}
}

func TestTOTPChangesAndRecoveryLoginRevokeOtherSessions(t *testing.T) {
	f := newPasskeyFixture(t)
	ctx := context.Background()
	id := f.member.ID

	keepTok, err := f.svc.CreateSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	otherTok, err := f.svc.CreateSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}

	secret, _, err := f.svc.SetupTOTP(ctx, id, "alice")
	if err != nil {
		t.Fatal(err)
	}
	key, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	step := time.Now().UTC().Unix() / 30

	// Enabling 2FA keeps caller's session and revokes other sessions.
	if err := f.svc.VerifyAndEnableTOTP(ctx, id, ComputeTOTP(key, step-1), keepTok); err != nil {
		t.Fatalf("VerifyAndEnableTOTP: %v", err)
	}
	if _, err := f.svc.VerifySession(ctx, keepTok); err != nil {
		t.Fatalf("caller session should survive enabling 2FA: %v", err)
	}
	if _, err := f.svc.VerifySession(ctx, otherTok); err == nil {
		t.Fatal("other session should be revoked when enabling 2FA")
	}

	// Disabling 2FA also revokes other sessions while keeping caller's session.
	otherTok2, err := f.svc.CreateSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.DisableTOTP(ctx, id, "alice-password-1", ComputeTOTP(key, step), keepTok); err != nil {
		t.Fatalf("DisableTOTP: %v", err)
	}
	if _, err := f.svc.VerifySession(ctx, keepTok); err != nil {
		t.Fatalf("caller session should survive disabling 2FA: %v", err)
	}
	if _, err := f.svc.VerifySession(ctx, otherTok2); err == nil {
		t.Fatal("other session should be revoked when disabling 2FA")
	}

	// Re-enable 2FA, generate a recovery key, and sign in with the recovery key -> revokes all prior sessions.
	secret2, _, err := f.svc.SetupTOTP(ctx, id, "alice")
	if err != nil {
		t.Fatal(err)
	}
	key2, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret2)
	if err := f.svc.VerifyAndEnableTOTP(ctx, id, ComputeTOTP(key2, step+1), keepTok); err != nil {
		t.Fatalf("re-enable 2FA: %v", err)
	}
	recKey, err := f.svc.GenerateRecoveryKey(ctx, id)
	if err != nil {
		t.Fatalf("GenerateRecoveryKey: %v", err)
	}
	if _, _, err := f.svc.AuthenticateWithTOTP(ctx, "alice", "alice-password-1", recKey); err != nil {
		t.Fatalf("AuthenticateWithTOTP with recovery key: %v", err)
	}
	if _, err := f.svc.VerifySession(ctx, keepTok); err == nil {
		t.Fatal("existing sessions must be revoked when signing in with a recovery key")
	}
}

func TestSetHouseholdPasswordRevokesWatchDevices(t *testing.T) {
	f := newPasskeyFixture(t)
	ctx := context.Background()
	id := f.member.ID

	now := time.Now().UTC().Format(time.RFC3339)
	if err := f.svc.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO watch_devices (user_id, device_name, platform, token_prefix, token_hash, created_at, revoked_at)
			 VALUES (?, 'Living Room TV', 'apple', 'vbr_dev1', 'hash-device-1', ?, '')`,
			id, now,
		)
		return err
	}); err != nil {
		t.Fatalf("insert watch_device: %v", err)
	}

	if err := f.svc.SetHouseholdPassword(ctx, id, "ResetPassword123!"); err != nil {
		t.Fatalf("SetHouseholdPassword: %v", err)
	}

	var revokedAt string
	if err := f.svc.db.Main.QueryRowContext(ctx, "SELECT revoked_at FROM watch_devices WHERE user_id = ?", id).Scan(&revokedAt); err != nil {
		t.Fatalf("query watch_devices: %v", err)
	}
	if revokedAt == "" {
		t.Fatal("expected watch_devices.revoked_at to be set after owner password reset")
	}
}

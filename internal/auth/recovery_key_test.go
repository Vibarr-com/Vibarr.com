package auth

import (
	"context"
	"encoding/base32"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestGenerateRecoveryKeySixWordsUnbiased(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, 168)
	ctx := context.Background()
	owner, err := svc.CreateOwner(ctx, "owner", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	key, err := svc.GenerateRecoveryKey(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(key, "-")
	if len(parts) != 7 {
		t.Fatalf("recovery key %q has %d parts, want 7 (6 words + 2-digit suffix)", key, len(parts))
	}
	if len(parts[6]) != 2 {
		t.Fatalf("recovery key suffix %q len = %d, want 2", parts[6], len(parts[6]))
	}
}

func TestVerifyAndEnableTOTPClearsPriorRecoveryKey(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, 168)
	ctx := context.Background()
	owner, err := svc.CreateOwner(ctx, "owner", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}

	// Generate a recovery key before 2FA is enabled.
	preKey, err := svc.GenerateRecoveryKey(ctx, owner.ID)
	if err != nil {
		t.Fatalf("GenerateRecoveryKey: %v", err)
	}

	// Enable 2FA — any recovery key generated beforehand must be invalidated.
	secret, _, err := svc.SetupTOTP(ctx, owner.ID, owner.Username)
	if err != nil {
		t.Fatalf("SetupTOTP: %v", err)
	}
	rawKey, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatalf("decode TOTP secret: %v", err)
	}
	code := ComputeTOTP(rawKey, time.Now().UTC().Unix()/30)
	if err := svc.VerifyAndEnableTOTP(ctx, owner.ID, code); err != nil {
		t.Fatalf("VerifyAndEnableTOTP: %v", err)
	}

	// Attempting to bypass 2FA using the pre-2FA recovery key must fail.
	if _, need2FA, err := svc.AuthenticateWithTOTP(ctx, "owner", "StrongPass123!", preKey); err == nil || !need2FA {
		t.Fatalf("expected pre-2FA recovery key to be rejected after enabling 2FA, got need2FA=%v err=%v", need2FA, err)
	}
}

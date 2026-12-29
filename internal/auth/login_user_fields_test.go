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

func TestAuthenticateWithTOTPPopulatesFullUserFields(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := NewService(dbm, 24)
	ctx := context.Background()
	if _, err := svc.CreateOwner(ctx, "owner1", "StrongPass!123"); err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	member, err := svc.CreateHouseholdUser(ctx, CreateUserInput{
		Username:    "alice",
		Password:    "MemberPass!123",
		Role:        "member",
		WeeklyQuota: 5,
		AutoApprove: true,
		MaxRating:   "PG-13",
		Email:       "alice@example.com",
	})
	if err != nil {
		t.Fatalf("CreateHouseholdUser: %v", err)
	}
	secret, _, err := svc.SetupTOTP(ctx, member.ID, "alice")
	if err != nil {
		t.Fatalf("SetupTOTP: %v", err)
	}
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(secret))
	if err != nil {
		t.Fatalf("decode secret: %v", err)
	}
	code1 := ComputeTOTP(key, time.Now().UTC().Unix()/30)
	if err := svc.VerifyAndEnableTOTP(ctx, member.ID, code1); err != nil {
		t.Fatalf("VerifyAndEnableTOTP: %v", err)
	}

	svc.usedTOTPMu.Lock()
	clear(svc.usedTOTP)
	svc.usedTOTPMu.Unlock()

	code2 := ComputeTOTP(key, time.Now().UTC().Unix()/30)
	u, need2FA, err := svc.AuthenticateWithTOTP(ctx, "alice", "MemberPass!123", code2)
	if err != nil || need2FA {
		t.Fatalf("AuthenticateWithTOTP: need2FA=%v err=%v", need2FA, err)
	}
	if !u.TOTPEnabled {
		t.Errorf("TOTPEnabled = false, want true")
	}
	if u.WeeklyQuota != 5 {
		t.Errorf("WeeklyQuota = %d, want 5", u.WeeklyQuota)
	}
	if !u.AutoApprove {
		t.Errorf("AutoApprove = false, want true")
	}
	if u.MaxRating != "PG-13" {
		t.Errorf("MaxRating = %q, want PG-13", u.MaxRating)
	}
}

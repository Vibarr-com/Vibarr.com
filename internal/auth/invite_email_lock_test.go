package auth

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestAcceptInvitePreservesInvitedEmail(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := NewService(dbm, 24)
	ctx := context.Background()
	owner, err := svc.CreateOwner(ctx, "owner1", "StrongPass!123")
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}

	inv, err := svc.CreateInvite(ctx, owner.ID, CreateInviteInput{
		Role:         "member",
		Email:        "invited@example.com",
		MaxUses:      1,
		ExpiresHours: 24,
	})
	if err != nil || inv.Code == "" {
		t.Fatalf("CreateInvite: %v", err)
	}

	joined, err := svc.AcceptInvite(ctx, AcceptInviteInput{
		Code:     inv.Code,
		Username: "joiner1",
		Password: "JoinerPassword!1",
		Email:    "substituted@example.com",
	})
	if err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
	if joined.Email != "invited@example.com" {
		t.Fatalf("joined email = %q, want owner-invited email %q", joined.Email, "invited@example.com")
	}
}

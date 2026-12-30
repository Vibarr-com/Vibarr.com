package auth

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestHouseholdUserEmailMustBeUniqueWhenNonEmpty(t *testing.T) {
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

	// Multiple users with empty email must still succeed.
	if _, err := svc.CreateHouseholdUser(ctx, CreateUserInput{Username: "noemail1", Password: "MemberPassword!1", Role: "member"}); err != nil {
		t.Fatalf("noemail1: %v", err)
	}
	if _, err := svc.CreateHouseholdUser(ctx, CreateUserInput{Username: "noemail2", Password: "MemberPassword!1", Role: "member"}); err != nil {
		t.Fatalf("noemail2: %v", err)
	}

	// Duplicate non-empty email on create must be rejected (case-insensitively).
	if _, err := svc.CreateHouseholdUser(ctx, CreateUserInput{Username: "alice", Password: "MemberPassword!1", Role: "member", Email: "alice@example.com"}); err != nil {
		t.Fatalf("alice: %v", err)
	}
	if _, err := svc.CreateHouseholdUser(ctx, CreateUserInput{Username: "alice2", Password: "MemberPassword!1", Role: "member", Email: "ALICE@example.com"}); err == nil {
		t.Fatalf("expected error creating second user with duplicate email, got nil")
	}

	// Duplicate non-empty email on update must also be rejected.
	bob, err := svc.CreateHouseholdUser(ctx, CreateUserInput{Username: "bob", Password: "MemberPassword!1", Role: "member", Email: "bob@example.com"})
	if err != nil {
		t.Fatalf("bob: %v", err)
	}
	dupEmail := "alice@example.com"
	if err := svc.UpdateHouseholdUser(ctx, bob.ID, UpdateUserInput{Email: &dupEmail}); err == nil {
		t.Fatalf("expected error updating bob to alice's email, got nil")
	}
}

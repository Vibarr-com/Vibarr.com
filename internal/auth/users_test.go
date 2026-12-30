package auth_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
)

func TestHouseholdUsersKidsAllowlistAndFailClosedGuards(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := auth.NewService(dbm, 168)
	ctx := context.Background()

	owner, err := svc.CreateOwner(ctx, "admin", "OwnerPass123!")
	if err != nil || owner.Role != "owner" {
		t.Fatalf("CreateOwner: %+v err=%v", owner, err)
	}

	// Primary owner cannot be deleted
	if err := svc.DeleteHouseholdUser(ctx, owner.ID); err == nil {
		t.Fatalf("expected error deleting last owner")
	}

	// Kid created with AutoApprove=true MUST be forced to AutoApprove=false
	kid, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "kiddo", Password: "KidPassword1!", Role: "kid", WeeklyQuota: 3, AutoApprove: true, MaxRating: "PG",
	})
	if err != nil {
		t.Fatalf("CreateHouseholdUser kid: %v", err)
	}
	if kid.AutoApprove {
		t.Fatalf("kid must never have auto_approve enabled")
	}

	// Empty allowlist returns empty map (fail-closed)
	if keys := svc.AllowedKeysForKid(ctx, kid.ID); len(keys) != 0 {
		t.Fatalf("expected empty allowlist, got %+v", keys)
	}

	// Add approved title to kid allowlist
	entry, err := svc.AddKidsAllowlist(ctx, kid.ID, "movie", 508442, "Soul", 2020, "", owner.ID)
	if err != nil {
		t.Fatalf("AddKidsAllowlist: %v", err)
	}
	if keys := svc.AllowedKeysForKid(ctx, kid.ID); !keys["movie:508442"] {
		t.Fatalf("expected movie:508442 in allowlist, got %+v", keys)
	}

	// API key creation for kid must be rejected, and VerifyAPIKey must also fail closed for kid role
	if _, _, err := svc.CreateAPIKey(ctx, kid.ID, "kid-key", []string{"read"}); err == nil {
		t.Fatalf("expected CreateAPIKey to reject kid account")
	}

	// Session revoked on role change
	tok, _ := svc.CreateSession(ctx, kid.ID)
	if _, err := svc.VerifySession(ctx, tok); err != nil {
		t.Fatalf("expected valid kid session before role change: %v", err)
	}
	newRole := "member"
	if err := svc.UpdateHouseholdUser(ctx, kid.ID, auth.UpdateUserInput{Role: &newRole}); err != nil {
		t.Fatalf("UpdateHouseholdUser: %v", err)
	}
	if _, err := svc.VerifySession(ctx, tok); err == nil {
		t.Fatalf("expected session invalidated after role change")
	}
	_ = svc.DeleteKidsAllowlist(ctx, kid.ID, entry.ID)
}

func TestDeleteKidsAllowlistOnlyRemovesThatKidsEntry(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()
	svc := auth.NewService(dbm, 168)
	ctx := context.Background()
	owner, err := svc.CreateOwner(ctx, "admin", "OwnerPass123!")
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	first, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "first", Password: "KidPassword1!", Role: "kid"})
	if err != nil {
		t.Fatalf("create first kid: %v", err)
	}
	second, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "second", Password: "KidPassword1!", Role: "kid"})
	if err != nil {
		t.Fatalf("create second kid: %v", err)
	}
	entry, err := svc.AddKidsAllowlist(ctx, second.ID, "movie", 508442, "Soul", 2020, "", owner.ID)
	if err != nil {
		t.Fatalf("AddKidsAllowlist: %v", err)
	}

	if err := svc.DeleteKidsAllowlist(ctx, first.ID, entry.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleting another kid's entry: got %v, want sql.ErrNoRows", err)
	}
	if keys := svc.AllowedKeysForKid(ctx, second.ID); !keys["movie:508442"] {
		t.Fatalf("second kid's entry was removed through the first kid: %+v", keys)
	}
	if err := svc.DeleteKidsAllowlist(ctx, second.ID, entry.ID); err != nil {
		t.Fatalf("DeleteKidsAllowlist: %v", err)
	}
	if keys := svc.AllowedKeysForKid(ctx, second.ID); len(keys) != 0 {
		t.Fatalf("entry still present after delete: %+v", keys)
	}
}

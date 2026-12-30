package auth_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
)

func TestDeleteLastActiveOwnerRefusedWhenOtherOwnerDisabled(t *testing.T) {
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
	second, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "second", Password: "SecondPass1!", Role: "owner"})
	if err != nil {
		t.Fatalf("create second owner: %v", err)
	}
	yes := true
	if err := svc.UpdateHouseholdUser(ctx, second.ID, auth.UpdateUserInput{Disabled: &yes}); err != nil {
		t.Fatalf("disable second owner: %v", err)
	}

	if err := svc.DeleteHouseholdUser(ctx, owner.ID); err == nil {
		t.Fatalf("deleting the only active owner must be refused while the other owner is disabled")
	}
	if err := svc.DeleteHouseholdUser(ctx, second.ID); err != nil {
		t.Fatalf("deleting a disabled owner while an active owner remains: %v", err)
	}
}

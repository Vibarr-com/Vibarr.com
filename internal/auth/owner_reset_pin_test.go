package auth_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestOwnerResetFileRemovesOwnerProfilePINs(t *testing.T) {
	svc, dir, dbm := newRevokeTestService(t)
	enableOwnerResetFile(t, dbm)
	ctx := context.Background()
	owner, err := svc.CreateOwner(ctx, "owner", "OriginalPass123!")
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "coowner", Password: "CoOwnerPass123!", Role: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	member, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "viewer", Password: "ViewerPass123!", Role: "member"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{owner.ID, second.ID, member.ID} {
		if _, err := dbm.Main.ExecContext(ctx, "UPDATE users SET pin_hash = 'stored-pin-hash' WHERE id = ?", id); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "reset-owner-password"), []byte("BrandNewPass123!\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := svc.ConsumeOwnerResetFile(ctx, dir); !out.Applied {
		t.Fatalf("reset not applied: %s", out.Detail)
	}
	pin := func(id int64) string {
		var h string
		if err := dbm.Main.QueryRowContext(ctx, "SELECT pin_hash FROM users WHERE id = ?", id).Scan(&h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	if pin(owner.ID) != "" {
		t.Error("the recovered owner account can still be opened with its old profile PIN")
	}
	if pin(second.ID) != "" {
		t.Error("another owner account kept its profile PIN after the owner reset")
	}
	if pin(member.ID) == "" {
		t.Error("a member's profile PIN was removed by the owner reset")
	}
}

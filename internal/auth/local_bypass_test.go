package auth_test

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestLocalBypassAndNoAuthResolvePrimaryOwner(t *testing.T) {
	svc, _, _ := newRevokeTestService(t)
	ctx := context.Background()
	owner, err := svc.CreateOwner(ctx, "owner", "OriginalPass123!")
	if err != nil {
		t.Fatal(err)
	}
	member, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "viewer", Password: "ViewerPass123!", Role: "member"})
	if err != nil {
		t.Fatal(err)
	}

	u, err := svc.LookupLocalBypassUser(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if u.ID != owner.ID || u.Username != owner.Username || u.Role != "owner" || u.AuthMethod != "local_bypass" {
		t.Fatalf("unexpected local_bypass identity: %+v (want owner id=%d)", u, owner.ID)
	}
	if u.ID == member.ID {
		t.Fatalf("local_bypass must never resolve to a member account")
	}

	noAuthUser, err := svc.LookupNoAuthOwner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if noAuthUser.ID != owner.ID || noAuthUser.Role != "owner" || noAuthUser.AuthMethod != "no_auth" {
		t.Fatalf("unexpected no_auth identity: %+v", noAuthUser)
	}
}

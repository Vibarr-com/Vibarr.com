package auth

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCreateHouseholdUserEnforcesUsernameFormat(t *testing.T) {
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

	badNames := []string{
		"bad name",
		".leadingdot",
		"-leadingdash",
		"user/slash",
		"user@domain",
		strings.Repeat("a", 33),
	}
	for _, uname := range badNames {
		if _, err := svc.CreateHouseholdUser(ctx, CreateUserInput{
			Username: uname,
			Password: "MemberPassword!1",
			Role:     "member",
		}); err == nil {
			t.Errorf("expected error for invalid username %q, got nil", uname)
		}
	}

	if _, err := svc.CreateHouseholdUser(ctx, CreateUserInput{
		Username: "alex.m_01",
		Password: "MemberPassword!1",
		Role:     "member",
	}); err != nil {
		t.Fatalf("valid username rejected: %v", err)
	}
}

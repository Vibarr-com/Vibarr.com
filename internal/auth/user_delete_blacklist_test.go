package auth_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/blacklist"
	"github.com/vibarr/vibarr/internal/db"
)

func TestDeleteHouseholdUserRemovesPersonalBlacklistEntries(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	authSvc := auth.NewService(dbm, 24)
	blSvc := blacklist.NewService(dbm)

	if _, err := authSvc.CreateOwner(ctx, "owner1", "StrongPass123!"); err != nil {
		t.Fatal(err)
	}
	member, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "alice",
		Password: "MemberPass123!",
		Role:     "member",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := blSvc.Add(ctx, blacklist.AddInput{
		Scope:     "personal",
		Username:  member.Username,
		TMDBID:    550,
		MediaType: "movie",
		Title:     "Fight Club",
		Year:      1999,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := blSvc.Add(ctx, blacklist.AddInput{
		Scope:     "global",
		TMDBID:    603,
		MediaType: "movie",
		Title:     "The Matrix",
		Year:      1999,
	}); err != nil {
		t.Fatal(err)
	}

	if err := authSvc.DeleteHouseholdUser(ctx, member.ID); err != nil {
		t.Fatalf("DeleteHouseholdUser: %v", err)
	}

	personal, err := blSvc.List(ctx, "personal", member.Username)
	if err != nil {
		t.Fatal(err)
	}
	if len(personal) != 0 {
		t.Fatalf("expected 0 personal blacklist entries after user deletion, got %+v", personal)
	}
	global, err := blSvc.List(ctx, "global", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(global) != 1 {
		t.Fatalf("expected global blacklist entry preserved, got %+v", global)
	}
}

package auth

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestDeleteHouseholdUserRemovesPersonalBlacklistAndUpdateRejectsUnknownRole(t *testing.T) {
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
		Username: "alex",
		Password: "MemberPassword!1",
		Role:     "member",
	})
	if err != nil {
		t.Fatalf("CreateHouseholdUser: %v", err)
	}

	// Reject unknown role on update instead of silently succeeding.
	badRole := "superuser"
	if err := svc.UpdateHouseholdUser(ctx, member.ID, UpdateUserInput{Role: &badRole}); err == nil {
		t.Fatalf("expected error for unknown role %q, got nil", badRole)
	}

	// Seed one personal blacklist row for "alex" and one global row.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO media_blacklist (scope, username, tmdb_id, media_type, title, year, created_at)
			 VALUES ('user', 'alex', 101, 'movie', 'Personal Hide', 2020, '2026-01-01T00:00:00Z'),
			        ('global', '', 202, 'movie', 'Global Block', 2021, '2026-01-01T00:00:00Z')`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed blacklist: %v", err)
	}

	if err := svc.DeleteHouseholdUser(ctx, member.ID); err != nil {
		t.Fatalf("DeleteHouseholdUser: %v", err)
	}

	var personalCnt, globalCnt int
	if err := dbm.Main.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_blacklist WHERE scope = 'user' AND lower(username) = 'alex'`).Scan(&personalCnt); err != nil {
		t.Fatal(err)
	}
	if err := dbm.Main.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_blacklist WHERE scope = 'global' AND tmdb_id = 202`).Scan(&globalCnt); err != nil {
		t.Fatal(err)
	}
	if personalCnt != 0 {
		t.Fatalf("expected personal blacklist rows deleted with user, found %d", personalCnt)
	}
	if globalCnt != 1 {
		t.Fatalf("expected global blacklist row preserved, found %d", globalCnt)
	}
}

package blacklist_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/blacklist"
	"github.com/vibarr/vibarr/internal/db"
)

func TestBlacklistGlobalAndPersonalFiltering(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := blacklist.NewService(dbm)
	ctx := context.Background()

	g, err := svc.Add(ctx, blacklist.AddInput{Scope: "global", TMDBID: 101, MediaType: "movie", Title: "Blocked Film", Year: 2026})
	if err != nil {
		t.Fatalf("add global: %v", err)
	}
	_, err = svc.Add(ctx, blacklist.AddInput{Scope: "personal", Username: "alice", TMDBID: 202, MediaType: "tv", Title: "Hidden Show", Year: 2025})
	if err != nil {
		t.Fatalf("add personal: %v", err)
	}

	aliceHidden := svc.HiddenKeys(ctx, "alice")
	if !aliceHidden["movie:101"] || !aliceHidden["tv:202"] {
		t.Fatalf("expected both global and alice personal hidden, got %+v", aliceHidden)
	}
	bobHidden := svc.HiddenKeys(ctx, "bob")
	if !bobHidden["movie:101"] || bobHidden["tv:202"] {
		t.Fatalf("expected bob to see only global block, got %+v", bobHidden)
	}
	if !svc.IsGloballyBlocked(ctx, "blocked film", "movie") {
		t.Fatalf("expected case-insensitive global block match")
	}

	if err := svc.Delete(ctx, g.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if svc.IsGloballyBlocked(ctx, "blocked film", "movie") {
		t.Fatalf("expected block cleared after delete")
	}
}

func TestCycle60GlobalBlacklistUnicodeCaseFold(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()
	svc := blacklist.NewService(dbm)
	ctx := context.Background()
	if _, err := svc.Add(ctx, blacklist.AddInput{Scope: "global", TMDBID: 194, MediaType: "movie", Title: "AMÉLIE", Year: 2001}); err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"amélie", "Amélie", " AMÉLIE "} {
		if !svc.IsGloballyBlocked(ctx, title, "movie") {
			t.Fatalf("%q must match the global 'AMÉLIE' block (Unicode case fold)", title)
		}
		if !svc.IsGloballyBlockedByTMDBOrTitle(ctx, 999, title, "movie") {
			t.Fatalf("%q with an unrelated TMDB id must still match by title", title)
		}
	}
	if svc.IsGloballyBlocked(ctx, "amelia", "movie") || svc.IsGloballyBlocked(ctx, "amélie", "tv") || svc.IsGloballyBlocked(ctx, "", "movie") {
		t.Fatal("different string, different media type, or empty title must not match")
	}
}

func TestCycle61GlobalBlacklistFailsClosedOnDBError(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	svc := blacklist.NewService(dbm)
	ctx := context.Background()

	if blocked, err := svc.CheckGlobalBlock(ctx, 42, "Open Film", "movie"); err != nil || blocked {
		t.Fatalf("healthy DB, empty blacklist: want (false, nil), got (%v, %v)", blocked, err)
	}

	// Break the database: every query now fails.
	_ = dbm.Close()

	for _, tc := range []struct {
		tmdb  int64
		title string
	}{{42, "Open Film"}, {0, "Open Film"}} {
		blocked, err := svc.CheckGlobalBlock(ctx, tc.tmdb, tc.title, "movie")
		if err == nil || !errors.Is(err, blacklist.ErrBlacklistUnavailable) {
			t.Fatalf("tmdb=%d: want ErrBlacklistUnavailable on DB failure, got %v", tc.tmdb, err)
		}
		if !blocked {
			t.Fatalf("tmdb=%d: DB failure must fail closed (blocked=true)", tc.tmdb)
		}
		if !svc.IsGloballyBlockedByTMDBOrTitle(ctx, tc.tmdb, tc.title, "movie") {
			t.Fatalf("tmdb=%d: bool wrapper must fail closed on DB failure", tc.tmdb)
		}
	}
	if !svc.IsGloballyBlocked(ctx, "Open Film", "movie") {
		t.Fatal("IsGloballyBlocked must fail closed on DB failure")
	}
}

package blacklist

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestBlacklistPosterSanitizationAndUpsertID_Cycle139(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm)

	// 1. Unsafe poster URLs are stripped by db.SafePosterURL; valid TMDB CDN URLs pass.
	e1, err := svc.Add(ctx, AddInput{
		Scope:     "global",
		TMDBID:    1001,
		MediaType: "movie",
		Title:     "Unsafe Poster Movie",
		PosterURL: "javascript:alert(1)",
		Reason:    "bad",
	})
	if err != nil {
		t.Fatalf("Add unsafe poster: %v", err)
	}
	if e1.PosterURL != "" {
		t.Fatalf("expected unsafe poster URL stripped, got %q", e1.PosterURL)
	}

	validPoster := "https://image.tmdb.org/t/p/w500/abc123.jpg"
	e2, err := svc.Add(ctx, AddInput{
		Scope:     "global",
		TMDBID:    2002,
		MediaType: "movie",
		Title:     "Valid Poster Movie",
		PosterURL: validPoster,
		Reason:    "initial",
	})
	if err != nil {
		t.Fatalf("Add valid poster: %v", err)
	}
	if e2.PosterURL != validPoster {
		t.Fatalf("expected valid TMDB poster preserved, got %q", e2.PosterURL)
	}

	// Insert a third row so SQLite's last_insert_rowid moves past e2.ID.
	e3, err := svc.Add(ctx, AddInput{
		Scope:     "global",
		TMDBID:    3003,
		MediaType: "tv",
		Title:     "Other Show",
	})
	if err != nil || e3.ID == e2.ID {
		t.Fatalf("Add third row: e3=%+v err=%v", e3, err)
	}

	// 2. Re-adding e2 (ON CONFLICT DO UPDATE) returns e2.ID (not e3.ID) and preserves valid poster.
	e2Updated, err := svc.Add(ctx, AddInput{
		Scope:     "global",
		TMDBID:    2002,
		MediaType: "movie",
		Title:     "Valid Poster Movie",
		PosterURL: "",
		Reason:    "updated reason",
	})
	if err != nil {
		t.Fatalf("Upsert e2: %v", err)
	}
	if e2Updated.ID != e2.ID {
		t.Fatalf("expected upsert RETURNING id=%d, got %d (stale LastInsertId?)", e2.ID, e2Updated.ID)
	}

	list, err := svc.List(ctx, "global", "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, it := range list {
		if it.ID == e2.ID && it.PosterURL != validPoster {
			t.Fatalf("expected existing valid poster preserved on blank upsert, got %q", it.PosterURL)
		}
	}
}

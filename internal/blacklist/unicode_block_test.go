package blacklist

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestIsGloballyBlockedNormalizesUnicodeAndSpaces(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm)
	if _, err := svc.Add(ctx, AddInput{
		Scope:     "global",
		MediaType: "movie",
		TMDBID:    194,
		Title:     "Amélie",
		Year:      2001,
	}); err != nil {
		t.Fatal(err)
	}

	for _, variant := range []string{
		"Ame\u0301lie",
		"  Ame\u0301lie  ",
		"AMÉLIE",
		"amélie",
	} {
		if !svc.IsGloballyBlockedByTMDBOrTitle(ctx, 0, variant, "movie") {
			t.Errorf("IsGloballyBlockedByTMDBOrTitle(0, %q, movie) = false, want true", variant)
		}
	}
}

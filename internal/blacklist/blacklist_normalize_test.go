package blacklist

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestGlobalBlacklistBlocksArticlePunctuationAndAccentVariants(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := NewService(dbm)
	if _, err := svc.Add(ctx, AddInput{
		Scope:     "global",
		Username:  "owner",
		TMDBID:    111,
		MediaType: "movie",
		Title:     "The Blocked Café: Reloaded!",
	}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	for _, variant := range []string{
		"Blocked Café Reloaded",
		"the blocked café - reloaded",
		"BLOCKED CAFÉ: RELOADED",
	} {
		blocked, err := svc.CheckGlobalBlock(ctx, 222, variant, "movie")
		if err != nil {
			t.Fatalf("CheckGlobalBlock(%q): %v", variant, err)
		}
		if !blocked {
			t.Fatalf("variant %q bypassed global blacklist", variant)
		}
	}
}

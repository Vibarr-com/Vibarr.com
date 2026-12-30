package blacklist

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestGlobalBlockIgnoresAccentsWidthAndHiddenCharacters(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm)
	for i, title := range []string{"Amélie", "Saw", "Straße", "Smørrebrød", "Coeur"} {
		if _, err := svc.Add(ctx, AddInput{Scope: "global", MediaType: "movie", TMDBID: int64(100 + i), Title: title}); err != nil {
			t.Fatal(err)
		}
	}

	for _, variant := range []string{
		"Amelie",
		"AMELIE",
		"Sáw",
		"S\u200baw",
		"Sa\u0336w",
		"\uff33\uff41\uff57",
		"S\u3164aw",
		"S\u115fa\uffa0w",
		"STRASSE",
		"Smorrebrod",
		"Cœur",
	} {
		blocked, err := svc.CheckGlobalBlock(ctx, 0, variant, "movie")
		if err != nil {
			t.Fatalf("CheckGlobalBlock(%q): %v", variant, err)
		}
		if !blocked {
			t.Errorf("%q got past the global block list", variant)
		}
	}

	for _, other := range []string{"Sawdust", "Amelia", "Saws"} {
		if blocked, _ := svc.CheckGlobalBlock(ctx, 0, other, "movie"); blocked {
			t.Errorf("%q is a different title and must not be blocked", other)
		}
	}
}

func TestGlobalBlockKeepsSoundMarksThatChangeTheWord(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm)
	if _, err := svc.Add(ctx, AddInput{Scope: "global", MediaType: "movie", TMDBID: 300, Title: "ばば"}); err != nil {
		t.Fatal(err)
	}
	if blocked, _ := svc.CheckGlobalBlock(ctx, 0, "はは", "movie"); blocked {
		t.Error("a different Japanese word must not be blocked")
	}
	for _, same := range []string{"ばば", "は\u3099は\u3099"} {
		if blocked, _ := svc.CheckGlobalBlock(ctx, 0, same, "movie"); !blocked {
			t.Errorf("%q got past the global block list", same)
		}
	}
}

package blacklist

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestAddNormalizesSeriesAliasToTV(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm)
	entry, err := svc.Add(ctx, AddInput{
		Scope:     "global",
		TMDBID:    99991,
		MediaType: "series",
		Title:     "Example Show",
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if entry.MediaType != "tv" {
		t.Fatalf("entry.MediaType = %q, want \"tv\"", entry.MediaType)
	}
	blocked, err := svc.CheckGlobalBlock(ctx, 99991, "Example Show", "tv")
	if err != nil || !blocked {
		t.Fatalf("CheckGlobalBlock(tv) = (%v, %v), want (true, nil)", blocked, err)
	}
}

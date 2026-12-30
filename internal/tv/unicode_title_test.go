package tv

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestUnicodeNormalizationDeduplicatesAndMatchesSeries(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	svc := NewService(dbm)

	added, err := svc.AddSeries(ctx, AddSeriesInput{Title: "Poke\u0301mon", Year: 1997})
	if err != nil {
		t.Fatalf("AddSeries NFD: %v", err)
	}
	if added.Title != "Pok\u00e9mon" {
		t.Fatalf("stored title = %q, want canonical NFC %q", added.Title, "Pok\u00e9mon")
	}

	if _, err := svc.AddSeries(ctx, AddSeriesInput{Title: "Pok\u00e9mon", Year: 1997}); err == nil {
		t.Fatal("expected duplicate error when adding NFC version of existing series")
	} else {
		var dup *ErrDuplicateSeries
		if !errors.As(err, &dup) || dup.ExistingID != added.ID {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	found, err := svc.ListSeriesPage(ctx, ListOptions{Search: "Poke\u0301"})
	if err != nil {
		t.Fatalf("ListSeriesPage: %v", err)
	}
	if len(found) != 1 || found[0].ID != added.ID {
		t.Fatalf("search with NFD returned %d results, want 1 (%d)", len(found), added.ID)
	}
}

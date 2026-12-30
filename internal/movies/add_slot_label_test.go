package movies_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestAddMovieRepeatedSlotLabelIsDuplicateSlotLabel(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()
	svc := movies.NewService(dbm)
	ctx := context.Background()

	_, err = svc.AddMovie(ctx, movies.AddMovieInput{
		Title: "Blade Runner",
		Year:  1982,
		Slots: []movies.SlotInput{{Label: "4K", Edition: "Theatrical"}, {Label: "4K", Edition: "Final Cut"}},
	})
	if !errors.Is(err, movies.ErrDuplicateSlotLabel) {
		t.Fatalf("want ErrDuplicateSlotLabel, got %v", err)
	}
	if list, _ := svc.ListMovies(ctx); len(list) != 0 {
		t.Fatalf("half-added movie left behind: %+v", list)
	}
}

func TestSlotSanitizationAcrossAddAndUpdate(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()
	svc := movies.NewService(dbm)
	ctx := context.Background()

	longLabel := "4K\x07\n" + strings.Repeat("a", 200)
	longEdition := "Director's\x00\t" + strings.Repeat("b", 120)
	m, err := svc.AddMovie(ctx, movies.AddMovieInput{
		Title: "Alien",
		Year:  1979,
		Slots: []movies.SlotInput{{Label: longLabel, Profile: "any\x00", Edition: longEdition}},
	})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}
	if len(m.Slots) != 1 {
		t.Fatalf("expected 1 slot, got %d", len(m.Slots))
	}
	sl := m.Slots[0]
	if strings.ContainsAny(sl.Label, "\x07\n") || len([]rune(sl.Label)) > 120 {
		t.Fatalf("AddMovie did not sanitize slot label: %q", sl.Label)
	}
	if strings.ContainsAny(sl.Profile, "\x00") || len([]rune(sl.Profile)) > 80 {
		t.Fatalf("AddMovie did not sanitize slot profile: %q", sl.Profile)
	}
	if strings.ContainsAny(sl.Edition, "\x00\t") || len([]rune(sl.Edition)) > 80 {
		t.Fatalf("AddMovie did not sanitize slot edition: %q", sl.Edition)
	}

	updLabel := "Remux\x07\r\n" + strings.Repeat("x", 200)
	updEdition := "Extended\x00" + strings.Repeat("y", 120)
	updated, err := svc.UpdateSlot(ctx, m.ID, sl.ID, movies.SlotPatch{
		Label:   &updLabel,
		Edition: &updEdition,
	})
	if err != nil {
		t.Fatalf("UpdateSlot: %v", err)
	}
	if strings.ContainsAny(updated.Label, "\x07\r\n") || len([]rune(updated.Label)) > 120 {
		t.Fatalf("UpdateSlot did not sanitize slot label: %q", updated.Label)
	}
	if strings.ContainsAny(updated.Edition, "\x00") || len([]rune(updated.Edition)) > 80 {
		t.Fatalf("UpdateSlot did not sanitize slot edition: %q", updated.Edition)
	}
}

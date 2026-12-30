package sports

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCreateAndUpdateCapParticipantAndRoundLengths(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, nil, nil)
	longPart := strings.Repeat("A", 400)
	longRound := strings.Repeat("R", 200)
	ev, err := svc.Create(ctx, CreateInput{
		Sport:        "mma",
		League:       "UFC",
		EventDate:    "2026-12-20",
		Participants: longPart,
		RoundLabel:   longRound,
	})
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(ev.Participants) > 200 {
		t.Fatalf("Create participants len = %d, want <= 200", utf8.RuneCountInString(ev.Participants))
	}
	if utf8.RuneCountInString(ev.RoundLabel) > 80 {
		t.Fatalf("Create round_label len = %d, want <= 80", utf8.RuneCountInString(ev.RoundLabel))
	}

	ev, err = svc.Update(ctx, ev.ID, UpdateInput{
		Participants: &longPart,
		RoundLabel:   &longRound,
	})
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(ev.Participants) > 200 || utf8.RuneCountInString(ev.RoundLabel) > 80 {
		t.Fatalf("Update failed to cap fields: part=%d round=%d",
			utf8.RuneCountInString(ev.Participants), utf8.RuneCountInString(ev.RoundLabel))
	}
}

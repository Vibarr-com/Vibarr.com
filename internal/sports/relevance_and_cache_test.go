package sports

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCheckRelevanceRejectsWrongTeamAndWrongRoundYear(t *testing.T) {
	epl := Event{
		League:       "EPL",
		EventDate:    "2024-05-19",
		Participants: "Arsenal vs Everton",
	}
	if reason := checkRelevance(epl, "EPL.2024.05.19.Arsenal.vs.Everton.1080p.WEB.h264"); reason != "" {
		t.Fatalf("expected matching EPL release to pass, got %q", reason)
	}
	if reason := checkRelevance(epl, "EPL.2024.05.19.Chelsea.vs.Bournemouth.1080p.WEB.h264"); reason == "" {
		t.Fatal("expected release with unrelated teams on the same date to be rejected")
	}

	f1 := Event{
		League:     "Formula 1",
		EventDate:  "2024-04-21",
		RoundLabel: "Round 5",
	}
	if reason := checkRelevance(f1, "Formula1.2024.Round.5.Chinese.GP.Race.1080p"); reason != "" {
		t.Fatalf("expected same-year round release to pass, got %q", reason)
	}
	if reason := checkRelevance(f1, "Formula1.2019.Round.5.Spanish.GP.Race.1080p"); reason == "" {
		t.Fatal("expected round-only release from a different year to be rejected")
	}

	ufc := Event{
		League:       "UFC",
		EventDate:    "2024-12-07",
		RoundLabel:   "UFC 310",
		Participants: "Pantoja vs Asakura",
	}
	if reason := checkRelevance(ufc, "UFC.310.Pantoja.vs.Asakura.PPV.1080p.WEB.h264-GRP"); reason != "" {
		t.Fatalf("expected numbered UFC release without year to pass, got %q", reason)
	}

	monaco := Event{
		League:     "Formula 1",
		EventDate:  "2025-05-25",
		RoundLabel: "Monaco Grand Prix",
	}
	if reason := checkRelevance(monaco, "Formula1.2019.Monaco.Grand.Prix.Race.1080p"); reason == "" {
		t.Fatal("expected past-season Monaco Grand Prix release to be rejected")
	}

	cupFinal := Event{
		League:       "FA Cup",
		EventDate:    "2025-05-17",
		RoundLabel:   "Final",
		Participants: "Arsenal vs Chelsea",
	}
	if reason := checkRelevance(cupFinal, "FA.Cup.2020.Final.Arsenal.vs.Chelsea.1080p"); reason == "" {
		t.Fatal("expected past-season Final release to be rejected")
	}

	indy500 := Event{
		League:     "IndyCar",
		EventDate:  "2025-05-25",
		RoundLabel: "Indianapolis 500",
	}
	if reason := checkRelevance(indy500, "IndyCar.2019.Indianapolis.500.Race.1080p"); reason == "" {
		t.Fatal("expected past-season Indianapolis 500 release to be rejected")
	}
}

func TestUpdateClearsStaleCandidatesWhenEventMetadataChanges(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, nil, nil)
	ctx := context.Background()
	ev, err := svc.Create(ctx, CreateInput{
		Sport:        "football",
		League:       "NFL",
		EventDate:    "2024-11-17",
		Participants: "Chiefs vs Bills",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	now := time.Now().UTC().Format(sportsTimeFormat)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO sports_event_candidates (title_id, indexer_id, indexer_name, release_title, link, protocol, size_gb, score, rejected_reason, created_at) "+
				"VALUES (?, 1, 'idx', 'NFL.2024.11.17.Chiefs.vs.Bills.1080p', 'https://example.invalid/1.nzb', 'usenet', 4.0, 90, '', ?)",
			ev.ID, now,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Updating monitored only should keep cached candidates intact.
	mon := false
	if _, err := svc.Update(ctx, ev.ID, UpdateInput{Monitored: &mon}); err != nil {
		t.Fatalf("Update monitored: %v", err)
	}
	var count int
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM sports_event_candidates WHERE title_id = ?", ev.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("expected 1 cached candidate after monitored-only update, got %d", count)
	}

	// Changing event date must clear stale cached candidates.
	nextDate := "2024-11-24"
	if _, err := svc.Update(ctx, ev.ID, UpdateInput{EventDate: &nextDate}); err != nil {
		t.Fatalf("Update date: %v", err)
	}
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM sports_event_candidates WHERE title_id = ?", ev.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expected 0 cached candidates after date change, got %d", count)
	}
}

package sports_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/calendar"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/sports"
)

func TestEventStatusFollowsItsDownload(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()
	ctx := context.Background()
	svc := sports.NewService(dbm, nil, downloads.NewService(dbm))
	cal := calendar.NewService(dbm)

	ev, err := svc.Create(ctx, sports.CreateInput{Sport: "mma", League: "UFC", EventDate: "2026-12-12", RoundLabel: "UFC 310"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, query, args...)
			return err
		}); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	grab := func(release string) int64 {
		t.Helper()
		now := time.Now().UTC().Format(time.RFC3339Nano)
		var candidate int64
		if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx,
				"INSERT INTO sports_event_candidates (title_id, indexer_id, indexer_name, release_title, link, protocol, size_gb, score, rejected_reason, created_at) "+
					"VALUES (?, 1, 'Idx', ?, 'https://idx.example.invalid/1', 'usenet', 4.0, 90, '', ?) RETURNING id", ev.ID, release, now).Scan(&candidate)
		}); err != nil {
			t.Fatalf("add candidate: %v", err)
		}
		item, _, err := svc.GrabCandidate(ctx, ev.ID, candidate)
		if err != nil {
			t.Fatalf("GrabCandidate: %v", err)
		}
		return item.ID
	}
	expect := func(when, want string) {
		t.Helper()
		// The calendar is read first: it must be right without the sports page having been opened.
		rng, err := cal.Range(ctx, "2026-12-01", "2026-12-31", calendar.KindEvent, nil)
		if err != nil || len(rng.Items) != 1 {
			t.Fatalf("%s: calendar range %+v: %v", when, rng, err)
		}
		list, err := svc.List(ctx, nil)
		if err != nil || len(list) != 1 {
			t.Fatalf("%s: List %+v: %v", when, list, err)
		}
		got, err := svc.Get(ctx, ev.ID)
		if err != nil {
			t.Fatalf("%s: Get: %v", when, err)
		}
		if rng.Items[0].Status != want || list[0].Status != want || got.Status != want {
			t.Fatalf("%s: calendar=%q list=%q event=%q, want %q", when, rng.Items[0].Status, list[0].Status, got.Status, want)
		}
	}

	expect("before any grab", "upcoming")
	first := grab("UFC.310.1080p.WEB-DL-ONE")
	expect("after the grab", "grabbed")
	exec("UPDATE downloads SET state = 'failed' WHERE id = ?", first)
	expect("after the download failed", "searching")

	second := grab("UFC.310.1080p.WEB-DL-TWO")
	expect("after a second grab", "grabbed")
	exec("UPDATE downloads SET state = 'imported' WHERE id = ?", second)
	expect("after the import", "available")
	exec("DELETE FROM downloads WHERE title_id = ?", ev.ID)
	expect("after the download history was cleared", "available")
}

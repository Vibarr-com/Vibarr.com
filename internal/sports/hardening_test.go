package sports_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/sports"
)

func TestConcurrentUpdatePreservesDisjointFields(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := sports.NewService(dbm, nil, nil)
	ctx := context.Background()
	ev, err := svc.Create(ctx, sports.CreateInput{
		Sport:        "mma",
		League:       "UFC",
		EventDate:    "2026-12-20",
		Participants: "Alpha vs Beta",
		RoundLabel:   "UFC 312",
	})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		q := "UFC 312 Custom Override"
		_, uerr := svc.Update(ctx, ev.ID, sports.UpdateInput{SearchQuery: &q})
		errs <- uerr
	}()
	go func() {
		defer wg.Done()
		mon := false
		_, uerr := svc.Update(ctx, ev.ID, sports.UpdateInput{Monitored: &mon})
		errs <- uerr
	}()
	wg.Wait()
	close(errs)
	for uerr := range errs {
		if uerr != nil {
			t.Fatalf("concurrent Update failed: %v", uerr)
		}
	}

	got, err := svc.Get(ctx, ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SearchQuery != "UFC 312 Custom Override" || got.Monitored {
		t.Fatalf("concurrent update lost a field: search_query=%q monitored=%v", got.SearchQuery, got.Monitored)
	}
}

func TestSearchQueryUTF8TruncationAndGrabSizeBytes(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	dl := downloads.NewService(dbm)
	svc := sports.NewService(dbm, nil, dl)
	ctx := context.Background()

	ev, err := svc.Create(ctx, sports.CreateInput{
		Sport:       "f1",
		League:      "Formula 1",
		EventDate:   "2026-11-22",
		SearchQuery: strings.Repeat("日本語", 45),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(ev.SearchQuery) || utf8.RuneCountInString(ev.SearchQuery) != 120 {
		t.Fatalf("expected valid UTF-8 truncated to 120 runes, got valid=%v runes=%d",
			utf8.ValidString(ev.SearchQuery), utf8.RuneCountInString(ev.SearchQuery))
	}

	// Seed a fresh candidate with explicit size_gb and verify GrabCandidate forwards SizeBytes.
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
	var candID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		sealed := dbm.EncryptSecret("sports_event_candidates.link", "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567")
		return tx.QueryRowContext(ctx,
			"INSERT INTO sports_event_candidates (title_id, indexer_id, indexer_name, release_title, link, protocol, size_gb, score, rejected_reason, created_at) "+
				"VALUES (?, 1, 'Idx', 'Formula1.2026.11.22.Race.1080p-GRP', ?, 'torrent', 4.5, 90, '', ?) RETURNING id",
			ev.ID, sealed, now,
		).Scan(&candID)
	}); err != nil {
		t.Fatal(err)
	}

	item, _, err := svc.GrabCandidate(ctx, ev.ID, candID)
	if err != nil {
		t.Fatalf("GrabCandidate: %v", err)
	}
	var gotBytes int64
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT size_bytes FROM downloads WHERE id = ?", item.ID).Scan(&gotBytes); err != nil {
		t.Fatal(err)
	}
	wantBytes := int64(4.5 * (1 << 30))
	if gotBytes != wantBytes {
		t.Fatalf("GrabCandidate stored size_bytes = %d, want %d", gotBytes, wantBytes)
	}
}

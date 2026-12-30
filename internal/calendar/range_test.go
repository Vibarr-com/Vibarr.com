package calendar

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/sports"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestParseRangeValidation(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	// Default when both empty
	s, e, err := ParseRange("", "", now)
	if err != nil || s != "2026-11-24" || e != "2027-01-07" {
		t.Fatalf("default range: s=%q e=%q err=%v", s, e, err)
	}
	// Exact 93 days inclusive succeeds (Jan 1 .. Apr 3 in non-leap year: 31+28+31+3 = 93)
	if _, _, err := ParseRange("2026-01-01", "2026-04-03", now); err != nil {
		t.Fatalf("93-day range should succeed: %v", err)
	}
	// 94 days fails
	if _, _, err := ParseRange("2026-01-01", "2026-04-04", now); err == nil {
		t.Fatal("94-day range must fail")
	}
	// Single bound, reversed, invalid calendar dates, out-of-range years fail
	bad := [][2]string{
		{"2026-12-01", ""},
		{"", "2026-12-31"},
		{"2026-12-15", "2026-12-10"},
		{"2026-02-30", "2026-03-05"},
		{"1899-12-01", "1899-12-31"},
		{"2200-01-01", "2200-01-10"},
	}
	for _, tc := range bad {
		if _, _, err := ParseRange(tc[0], tc[1], now); err == nil {
			t.Fatalf("expected ParseRange(%q, %q) to fail", tc[0], tc[1])
		}
	}
}

func TestRangeQueryRBACAndAirDateGuard(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	tvSvc := tv.NewService(dbm)
	spSvc := sports.NewService(dbm, nil, nil)
	calSvc := NewService(dbm)
	fixedNow := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	calSvc.SetClock(func() time.Time { return fixedNow })

	sr1, _ := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 3})
	sr2, _ := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Adult Drama", Year: 2024, InitialSeasons: 1, EpsPerSeason: 2})
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, _ = tx.ExecContext(ctx, "UPDATE episodes SET air_date = '2026-12-10', name = 'Aired Ep' WHERE id = ?", sr1.Episodes[0].ID)
		_, _ = tx.ExecContext(ctx, "UPDATE episodes SET air_date = '2026-12-20', name = 'Future Ep' WHERE id = ?", sr1.Episodes[1].ID)
		// sr1.Episodes[2] stays undated ('')
		_, _ = tx.ExecContext(ctx, "UPDATE episodes SET air_date = '2026-12-16', name = 'Hidden Ep' WHERE id = ?", sr2.Episodes[0].ID)
		// sr2.Episodes[1] stays undated ('')
		return nil
	})
	ev, err := spSvc.Create(ctx, sports.CreateInput{
		Sport: "mma", League: "UFC", EventDate: "2026-12-18", Participants: "A vs B", RoundLabel: "Main Card",
	})
	if err != nil {
		t.Fatalf("sports.Create: %v", err)
	}

	// Owner (allowed == nil) sees all 3 dated items + 2 undated episodes
	rng, err := calSvc.Range(ctx, "2026-12-01", "2026-12-31", KindAll, nil)
	if err != nil {
		t.Fatalf("Range owner: %v", err)
	}
	if len(rng.Items) != 4 {
		t.Fatalf("expected 4 items (3 eps + 1 event), got %d: %+v", len(rng.Items), rng.Items)
	}
	if rng.UndatedCount != 2 || !rng.AirDateGuard || rng.Today != "2026-12-15" {
		t.Fatalf("unexpected range meta: %+v", rng)
	}
	// Verify AirDateGuarded on future vs past episode
	if rng.Items[0].AirDateGuarded {
		t.Fatalf("past ep should not be air_date_guarded: %+v", rng.Items[0])
	}
	if !rng.Items[3].AirDateGuarded || rng.Items[3].EpisodeID != sr1.Episodes[1].ID {
		t.Fatalf("future ep should be air_date_guarded: %+v", rng.Items[3])
	}

	// Kids allowlist containing only sr1: sees only sr1's 2 dated eps + 1 undated ep (never sr2 or ev!)
	kidRng, err := calSvc.Range(ctx, "2026-12-01", "2026-12-31", KindAll, map[int64]bool{sr1.ID: true})
	if err != nil {
		t.Fatalf("Range kid: %v", err)
	}
	if len(kidRng.Items) != 2 || kidRng.UndatedCount != 1 {
		t.Fatalf("kid allowlist leak: items=%d undated=%d (ev.ID=%d)", len(kidRng.Items), kidRng.UndatedCount, ev.ID)
	}

	// Empty allowlist (fail-closed): 0 items, 0 undated
	emptyRng, err := calSvc.Range(ctx, "2026-12-01", "2026-12-31", KindAll, map[int64]bool{})
	if err != nil || len(emptyRng.Items) != 0 || emptyRng.UndatedCount != 0 {
		t.Fatalf("empty allowlist must fail closed: %+v err=%v", emptyRng, err)
	}

	// B12a: kind=event must return UndatedCount == 0 even when undated episodes exist!
	evRng, err := calSvc.Range(ctx, "2026-12-01", "2026-12-31", KindEvent, nil)
	if err != nil || evRng.UndatedCount != 0 || len(evRng.Items) != 1 {
		t.Fatalf("kind=event undated mismatch: %+v err=%v", evRng, err)
	}
}

func TestRangePostRBACCapAndTruncation(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	tvSvc := tv.NewService(dbm)
	calSvc := NewService(dbm)

	// Hidden series with 2005 dated episodes sorting earlier (2026-12-05), plus allowed series sorting later (2026-12-20).
	hiddenSr, _ := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "AAA Hidden", Year: 2020, InitialSeasons: 1, EpsPerSeason: 1})
	kidSr, _ := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "ZZZ Kid Show", Year: 2022, InitialSeasons: 1, EpsPerSeason: 2})

	now := time.Now().UTC().Format(time.RFC3339)
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, _ = tx.ExecContext(ctx, "UPDATE episodes SET air_date = '2026-12-05' WHERE title_id = ?", hiddenSr.ID)
		for i := 2; i <= MaxItems+5; i++ {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO episodes (title_id, season_number, episode_number, air_date, status, created_at, updated_at) VALUES (?, 1, ?, '2026-12-05', 'missing', ?, ?)",
				hiddenSr.ID, i, now, now,
			); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET air_date = '2026-12-20' WHERE title_id = ?", kidSr.ID)
		return err
	})
	if err != nil {
		t.Fatalf("seed episodes: %v", err)
	}

	// B12b (kid): kid allowlist ONLY has kidSr -> must receive both kidSr episodes despite 2005 disallowed rows before them!
	kidRng, err := calSvc.Range(ctx, "2026-12-01", "2026-12-31", KindEpisode, map[int64]bool{kidSr.ID: true})
	if err != nil {
		t.Fatalf("kid Range: %v", err)
	}
	if len(kidRng.Items) != 2 || kidRng.Truncated {
		t.Fatalf("kid post-RBAC cap failed: len=%d truncated=%v", len(kidRng.Items), kidRng.Truncated)
	}

	// B12b (owner): >2000 valid rows -> len == 2000 && truncated == true
	ownerRng, err := calSvc.Range(ctx, "2026-12-01", "2026-12-31", KindEpisode, nil)
	if err != nil {
		t.Fatalf("owner Range: %v", err)
	}
	if len(ownerRng.Items) != MaxItems || !ownerRng.Truncated {
		t.Fatalf("owner cap failed: len=%d truncated=%v", len(ownerRng.Items), ownerRng.Truncated)
	}
}

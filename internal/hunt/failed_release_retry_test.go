package hunt

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

// A release that keeps failing without being blocklisted (import error, held replacement) must not
// be downloaded again on every hunt; after two failures the next best release gets its turn.
func TestAutoHuntStopsRetryingAReleaseThatKeepsFailing(t *testing.T) {
	best := "Retry.Movie.2021.1080p.WEB-DL.x265-AAA"
	second := "Retry.Movie.2021.1080p.WEBRip.x264-BBB"
	fs := &fakeSearcher{results: []indexers.SearchResult{
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: best, SizeGB: 4, Link: nzbLink("idx/1")},
		{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: second, SizeGB: 3, Link: nzbLink("idx/2")},
	}}
	dbm, movSvc, _, dlSvc, h := newTestEnv(t, fs)
	ctx := context.Background()
	addHeldProvider(t, dlSvc, "Retry")
	m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: "Retry Movie", Year: 2021, Slots: []movies.SlotInput{{Label: "main", Profile: "1080p-direct"}}})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}
	slotID := m.Slots[0].ID
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	h.SetClock(func() time.Time { return now })

	grabs := map[string]int{}
	var order []string
	lastReason := ""
	for round := 0; round < 8; round++ {
		now = now.Add(7 * time.Hour)
		rep, err := h.AutoHunt(ctx, AutoHuntOptions{MaxItems: 3, MinRetryHours: 6})
		if err != nil {
			t.Fatalf("AutoHunt: %v", err)
		}
		for _, item := range rep.Items {
			if item.Outcome != "grabbed" {
				lastReason = item.Reason
				continue
			}
			grabs[item.Release]++
			order = append(order, item.Release)
			stamp := now.Format(time.RFC3339Nano)
			if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
				var id int64
				if err := tx.QueryRowContext(ctx, "SELECT id FROM downloads WHERE slot_id = ? AND state = 'grabbed'", slotID).Scan(&id); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, "UPDATE downloads SET state = 'failed', last_error = 'import failed', updated_at = ? WHERE id = ?", stamp, id); err != nil {
					return err
				}
				downloads.ReleaseGrabbedTargetsTx(ctx, tx, id, &m.ID, slotID, 0, stamp)
				return nil
			}); err != nil {
				t.Fatalf("fail download: %v", err)
			}
		}
	}
	if grabs[best] != 2 || grabs[second] != 2 {
		t.Fatalf("want each release tried twice and then left alone, got %v in order %v", grabs, order)
	}
	if !strings.Contains(lastReason, "already failed 2 times") {
		t.Fatalf("the report should say why nothing is grabbed any more, got %q", lastReason)
	}
}

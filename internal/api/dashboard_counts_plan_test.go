package api

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

// A database analysed before the count indexes existed has statistics for the older indexes only;
// the Home counts must still be answered from the covering indexes.
func TestHomeCountsUseCoveringIndexesWithOlderStatistics(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for i := 1; i <= 200; i++ {
			kind := "movie"
			if i%2 == 0 {
				kind = "tv"
			}
			res, err := tx.ExecContext(ctx, "INSERT INTO titles (media_type, title, created_at, updated_at) VALUES (?, ?, 'now', 'now')", kind, fmt.Sprintf("Title %d", i))
			if err != nil {
				return err
			}
			id, _ := res.LastInsertId()
			if kind == "movie" {
				if _, err := tx.ExecContext(ctx, "INSERT INTO slots (title_id, label, created_at, updated_at) VALUES (?, 'Main', 'now', 'now')", id); err != nil {
					return err
				}
				continue
			}
			for ep := 1; ep <= 10; ep++ {
				if _, err := tx.ExecContext(ctx, "INSERT INTO episodes (title_id, season_number, episode_number, created_at, updated_at) VALUES (?, 1, ?, 'now', 'now')", id, ep); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"ANALYZE",
		"DELETE FROM sqlite_stat1 WHERE idx IN ('idx_slots_title_status', 'idx_episodes_title_status_air')",
		"ANALYZE sqlite_schema",
	} {
		if _, err := dbm.Main.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	for name, tc := range map[string]struct {
		query string
		args  []any
		index string
	}{
		"movie slots":     {movieSlotCountsSQL, nil, "COVERING INDEX idx_slots_title_status"},
		"series episodes": {seriesEpisodeCountsSQL, []any{"2026-01-01"}, "COVERING INDEX idx_episodes_title_status_air"},
	} {
		rows, err := dbm.Main.QueryContext(ctx, "EXPLAIN QUERY PLAN "+tc.query, tc.args...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		_ = rows.Close()
		if joined := strings.Join(plan, " | "); !strings.Contains(joined, tc.index) {
			t.Fatalf("%s counts read the table rows: %s", name, joined)
		}
	}
}

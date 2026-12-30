package diagnostics_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/downloads"
)

func TestFailedDownloadsStopWarningOnceSettled(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour).Format(time.RFC3339Nano)
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	const torrentRemoved = "Removed from Vibarr Built-In Torrent"
	if !downloads.RemovedByOwner(torrentRemoved) {
		t.Fatal("the built-in torrent removal text changed")
	}
	add := `INSERT INTO downloads (release_title, slot_id, episode_id, state, last_error, created_at, updated_at) VALUES ('r', ?, ?, ?, ?, ?, ?)`
	type row struct {
		slot, episode any
		state, reason string
	}
	for _, tc := range []struct {
		name     string
		slotFile string
		rows     []row
		want     string
	}{
		{"still missing", "", []row{{1, nil, "failed", "dead"}}, "warn"},
		{"replaced", "", []row{{1, nil, "failed", "dead"}, {1, nil, "imported", ""}}, "ok"},
		{"replacement blocked", "", []row{{1, nil, "failed", "dead"}, {1, nil, "blocked", ""}}, "warn"},
		{"other slot imported", "", []row{{1, nil, "failed", "dead"}, {2, nil, "imported", ""}}, "warn"},
		{"other episode imported", "", []row{{nil, 1, "failed", "dead"}, {nil, 2, "imported", ""}}, "warn"},
		{"episode replaced", "", []row{{nil, 1, "failed", "dead"}, {nil, 1, "imported", ""}}, "ok"},
		{"file in library", "/library/a.mkv", []row{{1, nil, "failed", "dead"}}, "ok"},
		{"removed by owner", "", []row{{1, nil, "failed", downloads.RemovedByOwnerReason}}, "ok"},
		{"torrent removed by owner", "", []row{{1, nil, "failed", torrentRemoved}}, "ok"},
		{"no target", "", []row{{nil, nil, "failed", "dead"}, {nil, nil, "imported", ""}}, "warn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := dbm.Main.ExecContext(ctx, q, args...); err != nil {
					t.Fatal(err)
				}
			}
			for _, table := range []string{"downloads", "slots", "episodes", "titles"} {
				exec("DELETE FROM " + table)
			}
			exec(`INSERT INTO titles (id, title, media_type, created_at, updated_at) VALUES (1, 'Charade', 'movie', ?, ?)`, old, old)
			exec(`INSERT INTO slots (id, title_id, label, file_path, created_at, updated_at) VALUES (1, 1, 'a', ?, ?, ?), (2, 1, 'b', '', ?, ?)`, tc.slotFile, old, old, old, old)
			exec(`INSERT INTO episodes (id, title_id, episode_number, created_at, updated_at) VALUES (1, 1, 1, ?, ?), (2, 1, 2, ?, ?)`, old, old, old, old)
			for _, r := range tc.rows {
				exec(add, r.slot, r.episode, r.state, r.reason, old, old)
			}
			c := findCheck(t, diagnostics.BuildPipelineChecks(ctx, dbm, diagnostics.PipelineOptions{Now: now}), "Stuck & Failed Downloads")
			if c.Status != tc.want {
				t.Fatalf("got %+v, want %s", c, tc.want)
			}
			if tc.want == "warn" && !strings.Contains(c.Detail, "1 failed") {
				t.Fatalf("got %+v, want 1 failed", c)
			}
		})
	}
}

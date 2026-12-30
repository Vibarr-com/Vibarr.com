package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHotQueryIndexesActive(t *testing.T) {
	dir := t.TempDir()
	m, err := Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	ctx := context.Background()
	wantIndexes := []string{
		"idx_titles_media_tmdb_lookup",
		"idx_titles_media_tvdb",
		"idx_titles_media_id",
		"idx_slots_file_path",
		"idx_episodes_file_path",
		"idx_downloads_client_ext",
		"idx_downloads_state",
		"idx_downloads_title_state",
		"idx_requests_media_tmdb_status",
		"idx_requests_user_created",
	}
	for _, idx := range wantIndexes {
		var name string
		if err := m.Main.QueryRowContext(ctx,
			"SELECT name FROM sqlite_master WHERE type = 'index' AND name = ?", idx,
		).Scan(&name); err != nil {
			t.Fatalf("expected index %s to exist: %v", idx, err)
		}
	}

	// Prove SQLite's query planner actually uses the new indexes on hot queries.
	planCases := []struct {
		name      string
		query     string
		args      []any
		wantIndex string
	}{
		{
			name:      "tmdb lookup",
			query:     "EXPLAIN QUERY PLAN SELECT id FROM titles WHERE media_type = 'movie' AND tmdb_id = ?",
			args:      []any{693134},
			wantIndex: "idx_titles_media_tmdb_lookup",
		},
		{
			name:      "tvdb lookup",
			query:     "EXPLAIN QUERY PLAN SELECT id FROM titles WHERE media_type = 'tv' AND tvdb_id = ?",
			args:      []any{121361},
			wantIndex: "idx_titles_media_tvdb",
		},
		{
			name:      "episodes file_path conflict check",
			query:     "EXPLAIN QUERY PLAN SELECT COUNT(*) FROM episodes WHERE file_path = ?",
			args:      []any{"TV/Show/S01E01.mkv"},
			wantIndex: "idx_episodes_file_path",
		},
		{
			name:      "slots file_path conflict check",
			query:     "EXPLAIN QUERY PLAN SELECT COUNT(*) FROM slots WHERE file_path = ?",
			args:      []any{"Movies/Dune/Dune.mkv"},
			wantIndex: "idx_slots_file_path",
		},
		{
			name:      "downloads external_id correlation",
			query:     "EXPLAIN QUERY PLAN SELECT id FROM downloads WHERE client_id = ? AND lower(external_id) = lower(?)",
			args:      []any{1, "SABnzbd_nzo_abc"},
			wantIndex: "idx_downloads_client_ext",
		},
		{
			name:      "requests duplicate check",
			query:     "EXPLAIN QUERY PLAN SELECT id FROM requests WHERE media_type = ? AND tmdb_id = ? AND status IN ('pending','approved')",
			args:      []any{"movie", 693134},
			wantIndex: "idx_requests_media_tmdb_status",
		},
	}

	for _, tc := range planCases {
		rows, err := m.Main.QueryContext(ctx, tc.query, tc.args...)
		if err != nil {
			t.Fatalf("%s: query plan error: %v", tc.name, err)
		}
		var plan strings.Builder
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatalf("%s: scan plan: %v", tc.name, err)
			}
			plan.WriteString(detail)
			plan.WriteByte('\n')
		}
		_ = rows.Close()
		if !strings.Contains(plan.String(), tc.wantIndex) {
			t.Fatalf("%s: expected query plan to use %s, got:\n%s", tc.name, tc.wantIndex, plan.String())
		}
	}
}

func TestMaintainPrunesEPGCleanupAndSportsAndCheckpoints(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.db")
	actPath := filepath.Join(dir, "activity.db")
	m, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	ctx := context.Background()
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	old3d := now.Add(-72 * time.Hour).Format(time.RFC3339)
	recent1h := now.Add(-1 * time.Hour).Format(time.RFC3339)
	future2h := now.Add(2 * time.Hour).Format(time.RFC3339)
	old100d := now.Add(-100 * 24 * time.Hour).Format(time.RFC3339Nano)
	old45d := now.Add(-45 * 24 * time.Hour).Format(time.RFC3339Nano)
	recent5d := now.Add(-5 * 24 * time.Hour).Format(time.RFC3339Nano)

	var srcID int64
	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		// Seed IPTV EPG source in Main.
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO iptv_epg_sources (name, source_type, url, created_at, updated_at) VALUES ('Guide', 'url', 'http://example/epg.xml', ?, ?) RETURNING id",
			old100d, old100d,
		).Scan(&srcID); err != nil {
			return err
		}

		// Seed cleanup runs: 1 old finished (prune + cascade item), 1 old running (keep), 1 recent finished (keep).
		var oldRunID int64
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO cleanup_runs (rule_id, rule_name, trigger, mode, state, started_at, finished_at) VALUES (1, 'R1', 'manual', 'preview', 'ok', ?, ?) RETURNING id",
			old100d, old100d,
		).Scan(&oldRunID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO cleanup_run_items (run_id, kind, item_id, rel_path, action) VALUES (?, 'slot', 1, 'Movies/A.mkv', 'preview')",
			oldRunID,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO cleanup_runs (rule_id, rule_name, trigger, mode, state, started_at) VALUES (1, 'R1', 'manual', 'preview', 'running', ?), (1, 'R1', 'manual', 'preview', 'ok', ?)",
			old100d, recent5d,
		); err != nil {
			return err
		}

		// Seed sports title + 1 old candidate (>30d, prune) + 1 recent candidate (keep).
		var sportTitleID int64
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('event', 'UFC 320', 2026, ?, ?) RETURNING id",
			old45d, old45d,
		).Scan(&sportTitleID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO sports_event_candidates (title_id, release_title, link, created_at) VALUES (?, 'UFC.320.Old', 'http://example/1', ?), (?, 'UFC.320.New', 'http://example/2', ?)",
			sportTitleID, old45d, sportTitleID, recent5d,
		); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := m.WriteCache(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO iptv_epg_programs (source_id, generation, channel_tvg_id, title, start_utc, end_utc) VALUES (?, 1, 'ch1', 'Old Show', ?, ?), (?, 1, 'ch1', 'Live Show', ?, ?)",
			srcID, old3d, old3d, srcID, recent1h, future2h,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rep := m.Maintain(ctx, now)
	if rep.OldEPGProgramsPruned != 1 {
		t.Fatalf("OldEPGProgramsPruned = %d, want 1", rep.OldEPGProgramsPruned)
	}
	if rep.OldCleanupRunsPruned != 1 {
		t.Fatalf("OldCleanupRunsPruned = %d, want 1", rep.OldCleanupRunsPruned)
	}
	if rep.OldSportsCandPruned != 1 {
		t.Fatalf("OldSportsCandPruned = %d, want 1", rep.OldSportsCandPruned)
	}

	var epgLeft, runsLeft, runItemsLeft, sportsCandLeft int
	_ = m.Cache.QueryRowContext(ctx, "SELECT COUNT(*) FROM iptv_epg_programs").Scan(&epgLeft)
	_ = m.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM cleanup_runs").Scan(&runsLeft)
	_ = m.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM cleanup_run_items").Scan(&runItemsLeft)
	_ = m.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM sports_event_candidates").Scan(&sportsCandLeft)
	if epgLeft != 1 || runsLeft != 2 || runItemsLeft != 0 || sportsCandLeft != 1 {
		t.Fatalf("remaining counts epg=%d runs=%d runItems=%d sportsCand=%d, want 1/2/0/1",
			epgLeft, runsLeft, runItemsLeft, sportsCandLeft)
	}

	// Verify synchronized CheckpointAndOptimize truncates WAL & reports DBStats.
	cp := m.CheckpointAndOptimize(ctx)
	if !cp.OK || cp.Main == nil || cp.Activity == nil {
		t.Fatalf("CheckpointAndOptimize failed: %+v", cp)
	}
	if !cp.Main.MemoryShrunk || !cp.Activity.MemoryShrunk {
		t.Fatalf("expected PRAGMA shrink_memory to succeed on both DBs: %+v", cp)
	}
	if cp.Main.WALBytesAfter != 0 {
		t.Fatalf("expected truncated WAL = 0 bytes, got %d", cp.Main.WALBytesAfter)
	}

	stats := m.DBStats(ctx)
	if stats.Main.DBBytes <= 0 || stats.Main.PageCount <= 0 || stats.Main.PageSize <= 0 {
		t.Fatalf("unexpected DBStats: %+v", stats)
	}
}

func TestCloseCheckpointsWALCleanly(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.db")
	actPath := filepath.Join(dir, "activity.db")
	m, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)
	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'test_close', 'true', ?)",
			now,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := m.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	if fi, err := os.Stat(mainPath + "-wal"); err == nil && fi.Size() > 0 {
		t.Fatalf("expected main.db-wal to be removed or 0 bytes after Close(), got %d bytes", fi.Size())
	}
}

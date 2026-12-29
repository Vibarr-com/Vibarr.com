package db

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func seedLargeLibrary(t *testing.T, dbm *Manager) {
	t.Helper()
	ctx := context.Background()
	scale := 1
	if raceEnabled {
		scale = 10
	}
	const series = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?) "
	for _, s := range []struct {
		stmt string
		rows int
	}{
		{`INSERT INTO users (username, password_hash, role, created_at)
			SELECT 'user' || i, 'x', 'member', '2026-01-01T00:00:00Z' FROM n`, 20},
		{`INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at)
			SELECT CASE WHEN i % 3 = 0 THEN 'tv' ELSE 'movie' END, i, 'Title ' || i, 1980 + i % 45,
			       '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z' FROM n`, 15000},
		{`INSERT INTO watch_history (session_key, user_id, username, media_type, title_id, tmdb_id, title, rel_path,
				play_mode, started_at, updated_at, watched_sec, duration_s, completed)
			SELECT 's' || i, 1 + i % 20, 'user' || (1 + i % 20), CASE WHEN i % 3 = 0 THEN 'tv' ELSE 'movie' END,
			       1 + i % 1500, 1 + i % 1500, 'Title ' || (1 + i % 1500), 'lib/' || i || '.mkv',
			       CASE WHEN i % 4 = 0 THEN 'transcode' ELSE 'direct_play' END,
			       strftime('%Y-%m-%dT%H:%M:%SZ', '2026-01-01', '+' || (i * 7) || ' minutes'),
			       strftime('%Y-%m-%dT%H:%M:%SZ', '2026-01-01', '+' || (i * 7 + 40) || ' minutes'),
			       600 + i % 3000, 5400, i % 2 FROM n`, 60000},
		{`INSERT INTO watch_progress (user_id, media_type, title_id, tmdb_id, rel_path, position_s, duration_s, completed, updated_at)
			SELECT 1 + i % 20, CASE WHEN i % 3 = 0 THEN 'tv' ELSE 'movie' END, 1 + i % 1500, 1 + i % 1500,
			       'lib/' || i || '.mkv', i % 5400, 5400, CASE WHEN i % 10 = 0 THEN 0 ELSE 1 END,
			       strftime('%Y-%m-%dT%H:%M:%SZ', '2026-01-01', '+' || (i * 11) || ' minutes') FROM n`, 30000},
		{`INSERT INTO requests (user_id, requested_by, media_type, tmdb_id, title, year, status, created_at, updated_at)
			SELECT 1 + i % 20, 'user' || (1 + i % 20), CASE WHEN i % 3 = 0 THEN 'tv' ELSE 'movie' END, 100000 + i,
			       'Wanted ' || i, 2000 + i % 25,
			       CASE i % 10 WHEN 0 THEN 'pending' WHEN 1 THEN 'approved' WHEN 2 THEN 'denied' ELSE 'fulfilled' END,
			       strftime('%Y-%m-%dT%H:%M:%SZ', '2026-01-01', '+' || i || ' hours'),
			       strftime('%Y-%m-%dT%H:%M:%SZ', '2026-01-01', '+' || (i + 5) || ' hours') FROM n`, 8000},
		{`INSERT INTO downloads (title_id, release_title, protocol, state, final_path, final_root_id, created_at, updated_at)
			SELECT 1 + i % 1500, 'Title.' || i || '.1080p', 'usenet',
			       CASE WHEN i % 200 = 0 THEN 'downloading' WHEN i % 50 = 0 THEN 'failed' ELSE 'imported' END,
			       CASE WHEN i % 50 = 0 THEN '' ELSE 'Title ' || i || '/file.mkv' END,
			       CASE WHEN i % 50 = 0 THEN '' ELSE 'main' END,
			       '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z' FROM n`, 40000},
		{`INSERT INTO user_playlists (user_id, name, created_at, updated_at)
			SELECT 1 + i % 20, 'List ' || i, '2026-01-01T00:00:00Z',
			       strftime('%Y-%m-%dT%H:%M:%SZ', '2026-01-01', '+' || i || ' minutes') FROM n`, 400},
		{`INSERT INTO user_playlist_items (playlist_id, position, media_type, title_id, added_at)
			SELECT 1 + i % 40, i / 40, 'movie', 1 + i % 1500, '2026-01-01T00:00:00Z' FROM n`, 40000},
	} {
		if _, err := dbm.Main.ExecContext(ctx, series+s.stmt, max(s.rows/scale, 20)); err != nil {
			t.Fatalf("seed: %v\n%s", err, s.stmt)
		}
	}
	if _, err := dbm.Main.ExecContext(ctx, "ANALYZE"); err != nil {
		t.Fatal(err)
	}
}

func openLargeLibrary(t *testing.T) *Manager {
	t.Helper()
	dir := t.TempDir()
	dbm, err := Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	seedLargeLibrary(t, dbm)
	return dbm
}

type largeLibraryPlan struct {
	name  string
	query string
	args  []any
	want  string
}

func TestLargeLibraryQueriesUseIndexes(t *testing.T) {
	dbm := openLargeLibrary(t)
	const since = "2026-01-15T00:00:00Z"
	const userStarted = "idx_watch_history_user_started (user_id=? AND started_at>?)"
	for _, p := range []largeLibraryPlan{
		{"watch statistics totals", `SELECT COUNT(*), COALESCE(SUM(watched_sec), 0), COUNT(DISTINCT user_id)
			FROM watch_history WHERE started_at >= ? AND user_id = ?`, []any{since, 3}, userStarted},
		{"watch statistics by day", `SELECT SUBSTR(started_at, 1, 10) AS d, COUNT(*), COALESCE(SUM(watched_sec), 0)
			FROM watch_history WHERE started_at >= ? AND user_id = ? GROUP BY d`, []any{since, 3}, userStarted},
		{"watch statistics by play mode", `SELECT play_mode, COUNT(*), COALESCE(SUM(watched_sec), 0)
			FROM watch_history WHERE started_at >= ? AND user_id = ?
			GROUP BY play_mode ORDER BY SUM(watched_sec) DESC, COUNT(*) DESC`, []any{since, 3}, userStarted},
		{"watch statistics by hour", `SELECT started_at FROM watch_history WHERE started_at >= ? AND user_id = ?`,
			[]any{since, 3}, userStarted},
		{"requests waiting for approval", `SELECT COUNT(*) FROM requests WHERE status = 'pending'`, nil,
			"idx_requests_status_user (status=?)"},
		{"requests a member is waiting on", `SELECT COUNT(*) FROM requests
			WHERE status = 'pending' AND (user_id = ? OR (user_id = 0 AND requested_by = ?))`, []any{3, "user3"},
			"idx_requests_status_user (status=? AND user_id=?)"},
		{"requests approved and not yet in the library", `SELECT id, media_type, COALESCE(tmdb_id, 0), title, COALESCE(year, 0)
			FROM requests WHERE status = 'approved'`, nil, "idx_requests_status_user (status=?)"},
		{"requests that became ready", `SELECT r.id, r.media_type, r.tmdb_id, r.title, r.year, r.updated_at FROM requests r
			WHERE (r.user_id = ? OR (r.user_id = 0 AND r.requested_by = ?)) AND r.status = 'fulfilled'
			AND NOT EXISTS (SELECT 1 FROM request_ready_seen s WHERE s.request_id = r.id)
			ORDER BY r.updated_at DESC, r.id DESC LIMIT ?`, []any{3, "user3", 20},
			"idx_requests_status_user (status=? AND user_id=?)"},
		{"duplicate check of imported files", `SELECT COALESCE(final_root_id, ''), final_path FROM downloads
			WHERE final_path != '' AND state NOT IN ('failed', 'blocked')`, nil,
			"COVERING INDEX idx_downloads_final_files"},
		{"imported files without a library folder", `SELECT EXISTS(SELECT 1 FROM downloads
			WHERE final_path <> '' AND final_root_id = '')`, nil,
			"COVERING INDEX idx_downloads_final_files (final_root_id=?)"},
		{"shuffle skips what a viewer finished", `SELECT rel_path, MAX(duration_s), MAX(completed) FROM watch_history
			WHERE user_id = ? AND rel_path != '' GROUP BY rel_path`, []any{3}, "idx_watch_history_user"},
		{"library listing count", `SELECT COUNT(*) FROM titles WHERE media_type = 'movie'`, nil,
			"COVERING INDEX idx_titles_media"},
		{"continue watching", `SELECT wp.rel_path, wp.position_s, COALESCE(t.title, ''), COALESCE(ep.season_number, 0)
			FROM watch_progress wp LEFT JOIN titles t ON t.id = wp.title_id LEFT JOIN episodes ep ON ep.id = wp.episode_id
			WHERE wp.user_id = ? AND wp.completed = 0 AND wp.position_s >= 30
			ORDER BY wp.updated_at DESC LIMIT 20`, []any{3}, "idx_watch_progress_user_updated (user_id=?)"},
		{"playlists and smart presets of a member", `SELECT id, user_id, name, description, smart_filter_json, created_at, updated_at
			FROM user_playlists WHERE user_id = ? ORDER BY updated_at DESC, id DESC`, []any{3},
			"idx_user_playlists_user_updated (user_id=?)"},
		{"playlist items in order", `SELECT id, position, media_type, title_id, episode_id, rel_path, root_id, added_at
			FROM user_playlist_items WHERE playlist_id = ? ORDER BY position ASC, id ASC`, []any{3},
			"idx_user_playlist_items_pos (playlist_id=?)"},
		{"a member's own requests", `SELECT id, requested_by, media_type, tmdb_id, title, year, status, notes, created_at
			FROM requests WHERE user_id = ? OR (user_id = 0 AND requested_by = ?) ORDER BY id DESC LIMIT 100`,
			[]any{3, "user3"}, "idx_requests_user_created (user_id=?)"},
		{"activity queue", `SELECT d.id, d.release_title, d.state FROM downloads d
			LEFT JOIN download_clients dc ON dc.id = d.client_id
			WHERE d.state IN ('grabbed','downloading','completed','stable','unpacked') ORDER BY d.id ASC`, nil,
			"idx_downloads_state (state=?)"},
	} {
		t.Run(p.name, func(t *testing.T) {
			if plan := queryPlan(t, dbm.Main, p.query, p.args...); !strings.Contains(plan, p.want) {
				t.Fatalf("plan = %s, want %s", plan, p.want)
			}
		})
	}
}

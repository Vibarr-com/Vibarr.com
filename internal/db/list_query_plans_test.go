package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func queryPlan(t *testing.T, conn *sql.DB, query string, args ...any) string {
	t.Helper()
	rows, err := conn.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("explain failed: %v", err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	return strings.Join(details, " | ")
}

func TestLibraryStatsCountsReadOnlyIndexes(t *testing.T) {
	dir := t.TempDir()
	dbm, err := Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	slots := queryPlan(t, dbm.Main, `
		SELECT t.id, COUNT(s.id), COALESCE(SUM(CASE WHEN s.status = 'available' THEN 1 ELSE 0 END), 0)
		FROM titles t LEFT JOIN slots s ON s.title_id = t.id
		WHERE t.media_type = 'movie' GROUP BY t.id`)
	if !strings.Contains(slots, "COVERING INDEX idx_slots_title_status") {
		t.Fatalf("slot counts read the slots table: %s", slots)
	}
	episodes := queryPlan(t, dbm.Main, `
		SELECT t.id, COUNT(e.id),
		       COALESCE(SUM(CASE WHEN e.status = 'missing' AND (e.air_date = '' OR e.air_date <= ?) THEN 1 ELSE 0 END), 0)
		FROM titles t LEFT JOIN episodes e ON e.title_id = t.id
		WHERE t.media_type = 'tv' GROUP BY t.id`, "2026-01-01")
	if !strings.Contains(episodes, "COVERING INDEX idx_episodes_title_status_air") {
		t.Fatalf("episode counts read the episodes table: %s", episodes)
	}
}

func TestListIndexMigrationsAreSafeToRunAgain(t *testing.T) {
	dir := t.TempDir()
	mainPath, actPath := filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db")
	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, stmt := range []string{
		"DROP INDEX idx_slots_title_status",
		"DELETE FROM schema_migrations WHERE version = 18",
	} {
		if _, err := dbm.Main.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}
	dbm, err = Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("reopen with one index present and one missing: %v", err)
	}
	defer dbm.Close()
	var n int
	if err := dbm.Main.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name IN ('idx_slots_title_status', 'idx_episodes_title_status_air')").Scan(&n); err != nil || n != 2 {
		t.Fatalf("indexes after reopen = %d (%v), want 2", n, err)
	}
}

func TestLargeLibraryIndexMigrationIsSafeToRunAgain(t *testing.T) {
	dir := t.TempDir()
	mainPath, actPath := filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db")
	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, stmt := range []string{
		"DROP INDEX idx_requests_status_user",
		"DELETE FROM schema_migrations WHERE version = 29",
	} {
		if _, err := dbm.Main.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}
	dbm, err = Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("reopen with one index missing: %v", err)
	}
	defer dbm.Close()
	var n int
	if err := dbm.Main.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name IN ('idx_watch_history_user_started', 'idx_requests_status_user', 'idx_downloads_final_files')").Scan(&n); err != nil || n != 3 {
		t.Fatalf("indexes after reopen = %d (%v), want 3", n, err)
	}
}

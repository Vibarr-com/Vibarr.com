package db

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestHotQueriesUseIndexes(t *testing.T) {
	dir := t.TempDir()
	dbm, err := Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	assertUsesIndex := func(name string, query string, useActivity bool, args ...any) {
		t.Helper()
		conn := dbm.Main
		if useActivity {
			conn = dbm.Activity
		}
		rows, err := conn.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatalf("%s explain failed: %v", name, err)
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err == nil {
				details = append(details, detail)
			}
		}
		joined := strings.Join(details, " | ")
		up := strings.ToUpper(joined)
		if !strings.Contains(up, "USING INDEX") && !strings.Contains(up, "USING COVERING INDEX") {
			t.Fatalf("%s expected index lookup, got plan: %s", name, joined)
		}
	}

	assertUsesIndex("release_blocklist lookup", "SELECT COUNT(*) FROM release_blocklist WHERE lower(release_title) = lower(?)", false, "Example.2025")
	assertUsesIndex("titles media+year lookup", "SELECT id, title FROM titles WHERE media_type = ? AND year = ?", false, "movie", 2024)
	assertUsesIndex("events entity lookup", "SELECT id, type, data_json FROM events WHERE entity_kind = ? AND entity_id = ? ORDER BY id DESC LIMIT 1", true, "download", "42")
}

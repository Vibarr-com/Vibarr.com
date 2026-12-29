package db_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

// Every grab looks for an active download of the same release by normalized title. That lookup must be
// an index search; scanning the whole download history made each grab slower as the table grew.
func TestActiveDuplicateLookupByReleaseTitleUsesAnIndex(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	const lookup = "SELECT id, state FROM downloads WHERE lower(trim(release_title)) = lower(trim(?)) " +
		"AND state IN ('grabbed', 'downloading', 'completed', 'stable', 'unpacked') ORDER BY id DESC LIMIT 1"
	rows, err := dbm.Main.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+lookup, "Some.Release.2016.1080p")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	joined := strings.Join(plan, " | ")
	if !strings.Contains(joined, "USING INDEX idx_downloads_release_key") {
		t.Fatalf("lookup does not use the release-title index, plan: %s", joined)
	}
}

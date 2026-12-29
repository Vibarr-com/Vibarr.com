package db

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestTitleSearchScansTheSearchIndex(t *testing.T) {
	dir := t.TempDir()
	dbm, err := Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	where := "media_type = 'movie' AND (title LIKE ? " + LikeEscape + " OR CAST(year AS TEXT) LIKE ? " + LikeEscape + ")"
	from := "titles INDEXED BY idx_titles_media_id_title_year"
	count := queryPlan(t, dbm.Main, "SELECT COUNT(*) FROM "+from+" WHERE "+where, "%x%", "%x%")
	if !strings.Contains(count, "COVERING INDEX idx_titles_media_id_title_year") {
		t.Fatalf("search count reads every title row: %s", count)
	}
	page := queryPlan(t, dbm.Main,
		"SELECT id, COALESCE(tmdb_id, 0), title, year, '', poster_url, monitored, pinned, pinned_at, created_at FROM "+from+" WHERE "+
			where+" ORDER BY id DESC LIMIT ? OFFSET ?", "%x%", "%x%", 100, 0)
	if !strings.Contains(page, "idx_titles_media_id_title_year") || strings.Contains(strings.ToUpper(page), "TEMP B-TREE") {
		t.Fatalf("search page does not walk the search index newest first: %s", page)
	}
	plain := queryPlan(t, dbm.Main,
		"SELECT id, title FROM titles WHERE media_type = 'movie' ORDER BY id DESC LIMIT ? OFFSET ?", 500, 0)
	if strings.Contains(strings.ToUpper(plain), "TEMP B-TREE") {
		t.Fatalf("plain newest-first page sorts: %s", plain)
	}
}

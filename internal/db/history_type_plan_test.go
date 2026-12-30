package db

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestHistoryByTypeReadsNewestFirstWithoutSorting(t *testing.T) {
	dir := t.TempDir()
	dbm, err := Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	plan := queryPlan(t, dbm.Activity,
		"SELECT id, type, COALESCE(level, 'info'), v, ts, entity_kind, entity_id, data_json FROM events WHERE type IN (?) ORDER BY id DESC LIMIT ?",
		"download.imported", 51)
	if strings.Contains(strings.ToUpper(plan), "TEMP B-TREE") || !strings.Contains(plan, "idx_events_type_id") {
		t.Fatalf("history by type sorts every matching row: %s", plan)
	}
}

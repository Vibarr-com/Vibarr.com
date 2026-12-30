package importer

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

// When the download list cannot be read completely, no finished job may be treated as given up:
// a retry of the same job that is still active would lose the protection of its files.
func TestImportGaveUpProtectsEverythingWhenRowsCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	dl := downloads.NewService(dbm)
	imp := New(dbm, dl, nil, Config{}, Options{StableFor: 0})

	failed, err := dl.CreateDownload(ctx, "Show.S01E01.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	retry, err := dl.CreateDownload(ctx, "Other.Show.S02E05.720p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := dbm.Main.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{"PRAGMA foreign_keys = OFF", nil},
		{"UPDATE downloads SET client_id = 7, external_id = 'job1', state = 'failed' WHERE id = ?", []any{failed.ID}},
		// A row whose client id cannot be read as a number stands in for any row-level read error.
		{"UPDATE downloads SET client_id = 'seven', external_id = 'job1' WHERE id = ?", []any{retry.ID}},
		{"PRAGMA foreign_keys = ON", nil},
	} {
		if _, err := conn.ExecContext(ctx, q.sql, q.args...); err != nil {
			_ = conn.Close()
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	_ = conn.Close()

	got := imp.importGaveUp(ctx, []downloads.CompletedDownload{{ClientID: 7, ExternalID: "job1"}})
	if len(got) != 0 {
		t.Fatalf("jobs treated as given up after an incomplete read: %v", got)
	}
}

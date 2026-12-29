package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// A guide copy into cache.db that fails part-way must leave the old table in place and the cache
// without a partial copy, so the next start can redo it.
func TestLegacyGuideCopyThatFailsKeepsTheOldTableForTheNextStart(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	ctx := context.Background()

	m, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	const total = 1200
	now := time.Now().UTC()
	start := now.Add(-1 * time.Hour).Format(time.RFC3339)
	end := now.Add(4 * time.Hour).Format(time.RFC3339)
	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM schema_meta WHERE key = ?", epgMovedToCacheMetaKey); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE TABLE iptv_epg_programs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			source_id INTEGER NOT NULL,
			channel_tvg_id TEXT NOT NULL DEFAULT '',
			channel_name TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			subtitle TEXT NOT NULL DEFAULT '',
			description TEXT NOT NULL DEFAULT '',
			category TEXT NOT NULL DEFAULT '',
			start_utc TEXT NOT NULL,
			end_utc TEXT NOT NULL
		)`); err != nil {
			return err
		}
		for i := 1; i <= total; i++ {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO iptv_epg_programs (source_id, channel_tvg_id, title, start_utc, end_utc) VALUES (7, 'news', ?, ?, ?)",
				fmt.Sprintf("Show %04d", i), start, end); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed old guide table: %v", err)
	}
	// Stands in for a cache disk that fills up after the first rows were written.
	if _, err := m.Cache.ExecContext(ctx, `CREATE TRIGGER guide_copy_fails BEFORE INSERT ON iptv_epg_programs
		WHEN NEW.title = 'Show 0700' BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatalf("create failing trigger: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	m2, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("re-Open: %v", err)
	}
	var oldTable, oldRows, cached int
	var marker string
	_ = m2.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'iptv_epg_programs'").Scan(&oldTable)
	if oldTable != 1 {
		t.Fatal("the old guide table was dropped although the copy failed: the uncopied guide is lost")
	}
	_ = m2.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM iptv_epg_programs").Scan(&oldRows)
	_ = m2.Cache.QueryRowContext(ctx, "SELECT COUNT(*) FROM iptv_epg_programs").Scan(&cached)
	if oldRows != total || cached != 0 {
		t.Fatalf("after the failed copy: old table rows = %d (want %d), cache rows = %d (want 0)", oldRows, total, cached)
	}
	if err := m2.Main.QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key = ?", epgMovedToCacheMetaKey).Scan(&marker); err == nil {
		t.Fatal("the move is marked done although the copy failed")
	}
	if _, err := m2.Cache.ExecContext(ctx, "DROP TRIGGER guide_copy_fails"); err != nil {
		t.Fatal(err)
	}
	if err := m2.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	m3, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("third Open: %v", err)
	}
	defer m3.Close()
	_ = m3.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'iptv_epg_programs'").Scan(&oldTable)
	_ = m3.Cache.QueryRowContext(ctx, "SELECT COUNT(*) FROM iptv_epg_programs").Scan(&cached)
	if oldTable != 0 || cached != total {
		t.Fatalf("after the retry: old table present = %d (want 0), cache rows = %d (want %d)", oldTable, cached, total)
	}
}

package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCacheDBSeparatesEPGAndMigratesLegacyMainTable(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")

	m, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ctx := context.Background()

	// Fresh vibarr.db must NOT contain iptv_epg_programs; cache.db must own it.
	var inMain, inCache int
	_ = m.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'iptv_epg_programs'").Scan(&inMain)
	_ = m.Cache.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'iptv_epg_programs'").Scan(&inCache)
	if inMain != 0 || inCache != 1 {
		t.Fatalf("table placement inMain=%d inCache=%d, want 0/1", inMain, inCache)
	}

	// Simulate an older vibarr.db that still has iptv_epg_programs populated and no migration marker.
	now := time.Now().UTC()
	futureEnd := now.Add(4 * time.Hour).Format(time.RFC3339)
	pastEnd := now.Add(-24 * time.Hour).Format(time.RFC3339)
	start := now.Add(-1 * time.Hour).Format(time.RFC3339)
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
		_, err := tx.ExecContext(ctx,
			"INSERT INTO iptv_epg_programs (source_id, channel_tvg_id, title, start_utc, end_utc) VALUES (7, 'espn', 'Live Game', ?, ?), (7, 'espn', 'Old Game', ?, ?)",
			start, futureEnd, pastEnd, pastEnd,
		)
		return err
	}); err != nil {
		t.Fatalf("seed legacy main EPG: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Re-open: unexpired row moves into cache.db, expired row is skipped, and legacy table is dropped from vibarr.db.
	m2, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("re-Open: %v", err)
	}
	defer m2.Close()

	_ = m2.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'iptv_epg_programs'").Scan(&inMain)
	if inMain != 0 {
		t.Fatalf("legacy iptv_epg_programs table still exists in vibarr.db")
	}
	var movedCount int
	var movedTitle string
	if err := m2.Cache.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(MIN(title), '') FROM iptv_epg_programs WHERE source_id = 7").Scan(&movedCount, &movedTitle); err != nil {
		t.Fatalf("query migrated cache EPG: %v", err)
	}
	if movedCount != 1 || movedTitle != "Live Game" {
		t.Fatalf("migrated cache EPG = %d %q, want 1 \"Live Game\"", movedCount, movedTitle)
	}
}

func TestOpenWithRecoveryRebuildsCorruptCacheDB(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	m, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	_ = m.Close()

	// Corrupt cache.db completely; OpenWithRecovery must quarantine and recreate it without touching vibarr.db.
	cachePath := filepath.Join(dir, "cache.db")
	if err := os.WriteFile(cachePath, []byte("not a sqlite database file at all"), 0o600); err != nil {
		t.Fatalf("corrupt cache.db: %v", err)
	}
	m2, rep, err := OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatalf("OpenWithRecovery: %v", err)
	}
	defer m2.Close()

	if !rep.CacheRecovered || rep.CacheQuarant == "" {
		t.Fatalf("expected CacheRecovered=true and quarantine path, got %+v", rep)
	}
	if rep.MainRecovered {
		t.Fatalf("main DB should not have been touched: %+v", rep)
	}
}

func TestMaintainPrunesExpiredAndExcessTMDBCache(t *testing.T) {
	dir := t.TempDir()
	m, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer m.Close()

	ctx := context.Background()
	now := time.Now().UTC()
	if err := m.WriteCache(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO tmdb_cache (cache_key, kind, payload_json, expires_at, updated_at) VALUES ('expired:1', 'search', '{}', ?, ?)",
			now.Add(-time.Minute).Unix(), now.Add(-time.Hour).Unix(),
		); err != nil {
			return err
		}
		stmt, err := tx.PrepareContext(ctx, "INSERT INTO tmdb_cache (cache_key, kind, payload_json, expires_at, updated_at) VALUES (?, 'search', '{}', ?, ?)")
		if err != nil {
			return err
		}
		defer stmt.Close()
		for i := 0; i < maxTMDBCacheRows+5; i++ {
			if _, err := stmt.ExecContext(ctx, fmt.Sprintf("live:%d", i), now.Add(time.Hour+time.Duration(i)*time.Second).Unix(), now.Unix()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed tmdb_cache: %v", err)
	}

	rep := m.Maintain(ctx, now)
	if rep.ExpiredTMDBCachePruned != 1 || rep.ExcessTMDBCachePruned != 5 {
		t.Fatalf("pruned expired=%d excess=%d, want 1/5", rep.ExpiredTMDBCachePruned, rep.ExcessTMDBCachePruned)
	}
	var remaining int
	_ = m.Cache.QueryRowContext(ctx, "SELECT COUNT(*) FROM tmdb_cache").Scan(&remaining)
	if remaining != maxTMDBCacheRows {
		t.Fatalf("remaining tmdb_cache rows = %d, want %d", remaining, maxTMDBCacheRows)
	}
}

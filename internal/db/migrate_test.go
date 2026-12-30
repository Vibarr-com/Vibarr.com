package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestSchedulesCheckRebuildAndRestoreMigration(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "legacy.db")
	actPath := filepath.Join(dir, "activity.db")

	// Create a pre-v0.0.31 database with the legacy 5-task CHECK constraint on schedules.
	legacy, err := sql.Open("sqlite", mainPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	legacyDDL := `
	CREATE TABLE schedules (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		task TEXT NOT NULL UNIQUE CHECK (task IN ('disk_sweep','swaparr_sweep','verified_backup','smart_cleanup','creator_sync')),
		enabled INTEGER NOT NULL DEFAULT 1,
		preset TEXT NOT NULL CHECK (preset IN ('every_5m','every_15m','every_30m','hourly','every_6h','daily','weekly')),
		at_hour INTEGER NOT NULL DEFAULT 3 CHECK (at_hour BETWEEN 0 AND 23),
		at_minute INTEGER NOT NULL DEFAULT 30 CHECK (at_minute BETWEEN 0 AND 59),
		weekday INTEGER NOT NULL DEFAULT 0 CHECK (weekday BETWEEN 0 AND 6),
		payload_json TEXT NOT NULL DEFAULT '{}',
		last_run_at TEXT NOT NULL DEFAULT '',
		last_status TEXT NOT NULL DEFAULT 'never',
		last_error TEXT NOT NULL DEFAULT '',
		last_summary TEXT NOT NULL DEFAULT '',
		last_duration_ms INTEGER NOT NULL DEFAULT 0,
		next_run_at TEXT NOT NULL,
		running_until TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);
	INSERT INTO schedules (id, task, enabled, preset, next_run_at, created_at, updated_at)
	VALUES (7, 'disk_sweep', 1, 'every_15m', '2026-12-11T10:00:00Z', '2026-12-11T09:00:00Z', '2026-12-11T09:00:00Z');
	`
	if _, err := legacy.Exec(legacyDDL); err != nil {
		t.Fatalf("seed legacy schedules: %v", err)
	}
	_ = legacy.Close()

	// Opening via db.Open runs applyMainSchema -> rebuilds schedules preserving id=7 and allowing missing_hunt!
	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("db.Open on legacy DB: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	var preset string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT preset FROM schedules WHERE id = 7 AND task = 'disk_sweep'").Scan(&preset); err != nil || preset != "every_15m" {
		t.Fatalf("legacy row id=7 not preserved: preset=%q err=%v", preset, err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO schedules (task, enabled, preset, next_run_at, created_at, updated_at) VALUES ('missing_hunt', 0, 'hourly', '2026-12-11T11:00:00Z', '2026-12-11T10:00:00Z', '2026-12-11T10:00:00Z')")
		return err
	}); err != nil {
		t.Fatalf("inserting missing_hunt failed after migration: %v", err)
	}

	// Second applyMainSchema must be a clean no-op.
	if err := applyMainSchema(ctx, dbm.Main, mainSchema); err != nil {
		t.Fatalf("second applyMainSchema failed: %v", err)
	}
}

func TestBackupCollisionPermissionsAndPerConnPragmas(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dir#hash")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbm, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open with # in path: %v", err)
	}
	defer dbm.Close()

	// Force connection recycling and verify per-connection PRAGMAs survive via DSN.
	dbm.Main.SetConnMaxLifetime(1 * time.Nanosecond)
	time.Sleep(2 * time.Millisecond)
	ctx := context.Background()
	var fk, busy int
	var jm string
	if err := dbm.Main.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("expected foreign_keys=1 after conn recycle, got %d err=%v", fk, err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy); err != nil || busy < 5000 {
		t.Fatalf("expected busy_timeout>=5000 after conn recycle, got %d err=%v", busy, err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&jm); err != nil || jm != "wal" {
		t.Fatalf("expected journal_mode=wal, got %q err=%v", jm, err)
	}

	// Two backups in the same second with identical label must not collide and must be 0600 on Unix.
	bkDir := filepath.Join(dir, "backups")
	f1, s1, err := dbm.CreateVerifiedBackup(ctx, bkDir, "auto")
	if err != nil || s1 <= 0 {
		t.Fatalf("backup 1 failed: %q %d %v", f1, s1, err)
	}
	f2, s2, err := dbm.CreateVerifiedBackup(ctx, bkDir, "auto")
	if err != nil || s2 <= 0 {
		t.Fatalf("backup 2 failed: %q %d %v", f2, s2, err)
	}
	if f1 == f2 {
		t.Fatalf("expected distinct filenames for same-second backups, both got %q", f1)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(bkDir, f1))
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected backup file mode 0600, got %04o", perm)
		}
	}
}

func TestIPTVChannelsFavoriteColumnMigration(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "legacy-iptv.db")
	legacy, err := sql.Open("sqlite", mainPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	// A v0.0.70 iptv_channels table without is_favorite.
	legacyDDL := `
	CREATE TABLE iptv_playlists (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		source_type TEXT NOT NULL DEFAULT 'url' CHECK (source_type IN ('url','upload')),
		url TEXT NOT NULL DEFAULT '',
		file_path TEXT NOT NULL DEFAULT '',
		enabled INTEGER NOT NULL DEFAULT 1,
		auto_refresh_hours INTEGER NOT NULL DEFAULT 24,
		last_synced_at TEXT NOT NULL DEFAULT '',
		last_error TEXT NOT NULL DEFAULT '',
		channel_count INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);
	CREATE TABLE iptv_channels (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		playlist_id INTEGER NOT NULL REFERENCES iptv_playlists(id) ON DELETE CASCADE,
		tvg_id TEXT NOT NULL DEFAULT '',
		name TEXT NOT NULL,
		number TEXT NOT NULL DEFAULT '',
		group_title TEXT NOT NULL DEFAULT '',
		logo_url TEXT NOT NULL DEFAULT '',
		stream_url TEXT NOT NULL,
		enabled INTEGER NOT NULL DEFAULT 1,
		kid_safe INTEGER NOT NULL DEFAULT 0,
		sort_order INTEGER NOT NULL DEFAULT 0,
		updated_at TEXT NOT NULL
	);
	INSERT INTO iptv_playlists (id, name, created_at, updated_at) VALUES (1, 'Old', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z');
	INSERT INTO iptv_channels (id, playlist_id, name, stream_url, updated_at) VALUES (5, 1, 'Legacy', 'http://h/x.ts', '2026-12-01T00:00:00Z');
	`
	if _, err := legacy.Exec(legacyDDL); err != nil {
		t.Fatalf("seed legacy iptv: %v", err)
	}
	_ = legacy.Close()

	dbm, err := Open(mainPath, filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open on legacy IPTV DB: %v", err)
	}
	defer dbm.Close()
	ctx := context.Background()
	var fav int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT is_favorite FROM iptv_channels WHERE id = 5").Scan(&fav); err != nil || fav != 0 {
		t.Fatalf("is_favorite must be added with default 0: fav=%d err=%v", fav, err)
	}
	if err := applyMainSchema(ctx, dbm.Main, mainSchema); err != nil {
		t.Fatalf("second applyMainSchema failed: %v", err)
	}
}

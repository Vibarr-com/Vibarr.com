package db_test

import (
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestMultiRootMigrationAddsRegistryAndProtectsReferencedFolders(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	dbm, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	const ts = "2026-01-01T00:00:00Z"
	const rootID = "0123456789abcdef0123456789abcdef"
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := dbm.Main.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mustExec("INSERT INTO titles (id, media_type, title, created_at, updated_at) VALUES (1, 'movie', 'Legacy', ?, ?)", ts, ts)
	mustExec("INSERT INTO slots (title_id, label, status, file_path, created_at, updated_at) VALUES (1, 'HD', 'available', 'Movies/Legacy/l.mkv', ?, ?)", ts, ts)
	mustExec("INSERT INTO library_roots (id, label, path, is_main, created_at, updated_at) VALUES (?, 'NAS', '/mnt/nas', 0, ?, ?)", rootID, ts, ts)
	mustExec("INSERT INTO titles (id, media_type, title, created_at, updated_at) VALUES (2, 'tv', 'On NAS', ?, ?)", ts, ts)
	mustExec("INSERT INTO title_locations (title_id, root_id, folder_rel, source, created_at, updated_at) VALUES (2, ?, 'TV/On NAS', 'owner', ?, ?)", rootID, ts, ts)
	mustExec("INSERT INTO season_locations (title_id, season_number, folder_rel) VALUES (2, 1, 'TV/On NAS/Season 01')")
	mustExec("INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, root_id, created_at, updated_at) VALUES (2, 1, 1, 'available', 'TV/On NAS/Season 01/e.mkv', ?, ?, ?)", rootID, ts, ts)

	if _, err := dbm.Main.Exec("DELETE FROM library_roots WHERE id = ?", rootID); err == nil {
		t.Fatal("a folder referenced by titles and files was deleted")
	}
	if _, err := dbm.Main.Exec("INSERT INTO library_roots (id, label, path, created_at, updated_at) VALUES ('short', 'x', '/x', ?, ?)", ts, ts); err == nil {
		t.Fatal("a malformed folder ID was accepted")
	}
	if _, err := dbm.Main.Exec("INSERT INTO slots (title_id, label, status, file_path, root_id, created_at, updated_at) VALUES (1, 'Bad', 'available', 'x.mkv', 'ffffffffffffffffffffffffffffffff', ?, ?)", ts, ts); err == nil {
		t.Fatal("a file row pointing at an unknown folder was accepted")
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}

	dbm, err = db.Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer dbm.Close()
	var version, applied int
	if err := dbm.Main.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != db.MainSchemaVersion {
		t.Fatalf("user_version = %d (%v), want %d", version, err, db.MainSchemaVersion)
	}
	if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM schema_migrations WHERE version = 6").Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("migration 0006 recorded %d times (%v)", applied, err)
	}
	var legacyRoot any
	if err := dbm.Main.QueryRow("SELECT root_id FROM slots WHERE title_id = 1").Scan(&legacyRoot); err != nil || legacyRoot != nil {
		t.Fatalf("existing file rows must keep a NULL folder, got %v (%v)", legacyRoot, err)
	}
	mustExec = func(q string, args ...any) {
		t.Helper()
		if _, err := dbm.Main.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mustExec("DELETE FROM titles WHERE id = 2")
	var locs int
	_ = dbm.Main.QueryRow("SELECT (SELECT COUNT(*) FROM title_locations) + (SELECT COUNT(*) FROM season_locations)").Scan(&locs)
	if locs != 0 {
		t.Fatalf("title and season folders must go with their title, %d rows left", locs)
	}
	mustExec("DELETE FROM library_roots WHERE id = ?", rootID)
}

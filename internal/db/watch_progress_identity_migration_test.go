package db_test

import (
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestWatchProgressIdentityMigrationKeepsRowsAndKeysByFolder(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	dbm, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	const ts = "2026-01-01T00:00:00Z"
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := dbm.Main.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// Put the database back in the shape it had before folder-aware progress.
	mustExec("DROP TABLE watch_progress")
	mustExec(`CREATE TABLE watch_progress (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		rel_path TEXT NOT NULL,
		title_id INTEGER REFERENCES titles(id) ON DELETE SET NULL,
		episode_id INTEGER REFERENCES episodes(id) ON DELETE SET NULL,
		media_type TEXT NOT NULL DEFAULT '',
		tmdb_id INTEGER NOT NULL DEFAULT 0,
		position_s REAL NOT NULL DEFAULT 0 CHECK (position_s >= 0),
		duration_s REAL NOT NULL DEFAULT 0 CHECK (duration_s >= 0),
		completed INTEGER NOT NULL DEFAULT 0,
		updated_at TEXT NOT NULL,
		UNIQUE(user_id, rel_path)
	)`)
	mustExec("INSERT INTO users (id, username, password_hash, role, created_at) VALUES (5, 'viewer', 'x', 'member', ?)", ts)
	mustExec("INSERT INTO titles (id, media_type, title, tmdb_id, created_at, updated_at) VALUES (1, 'movie', 'Kept', 77, ?, ?)", ts, ts)
	mustExec("INSERT INTO watch_progress (id, user_id, rel_path, title_id, media_type, tmdb_id, position_s, duration_s, completed, updated_at) VALUES (40, 5, 'Movies/Kept/k.mkv', 1, 'movie', 77, 600, 7200, 0, ?)", ts)
	mustExec("INSERT INTO watch_progress (id, user_id, rel_path, position_s, duration_s, completed, updated_at) VALUES (41, 5, 'Shows/s01e01.mkv', 1500, 1500, 1, ?)", ts)
	// Rows a database without enforced foreign keys could have kept: a deleted title and a deleted user.
	mustExec("PRAGMA foreign_keys = OFF")
	mustExec("INSERT INTO watch_progress (id, user_id, rel_path, title_id, position_s, duration_s, updated_at) VALUES (42, 5, 'Movies/Gone/g.mkv', 999, 10, 100, ?)", ts)
	mustExec("INSERT INTO watch_progress (id, user_id, rel_path, position_s, duration_s, updated_at) VALUES (43, 404, 'Movies/Orphan/o.mkv', 10, 100, ?)", ts)
	mustExec("PRAGMA foreign_keys = ON")
	mustExec("DELETE FROM schema_migrations WHERE version = 7")
	mustExec("PRAGMA user_version = 7")
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}

	dbm, err = db.Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("reopen after upgrade: %v", err)
	}
	defer dbm.Close()
	var version int
	if err := dbm.Main.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != db.MainSchemaVersion {
		t.Fatalf("user_version = %d (%v), want %d", version, err, db.MainSchemaVersion)
	}

	type row struct {
		root, rel, uid string
		titleID        any
		pos            float64
		completed      int
	}
	got := map[int64]row{}
	rows, err := dbm.Main.Query("SELECT id, root_id, rel_path, media_uid, title_id, position_s, completed FROM watch_progress ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		var r row
		if err := rows.Scan(&id, &r.root, &r.rel, &r.uid, &r.titleID, &r.pos, &r.completed); err != nil {
			t.Fatal(err)
		}
		got[id] = r
	}
	_ = rows.Close()
	if len(got) != 3 {
		t.Fatalf("rows after upgrade = %+v, want the 3 rows that belong to a user", got)
	}
	if r := got[40]; r.root != "" || r.rel != "Movies/Kept/k.mkv" || r.uid != "" || r.titleID != int64(1) || r.pos != 600 {
		t.Fatalf("row 40 = %+v", r)
	}
	if r := got[41]; r.completed != 1 || r.pos != 1500 {
		t.Fatalf("row 41 = %+v", r)
	}
	if r := got[42]; r.titleID != nil {
		t.Fatalf("row 42 kept a link to a deleted title: %+v", r)
	}

	const secondRoot = "0123456789abcdef0123456789abcdef"
	if _, err := dbm.Main.Exec("INSERT INTO watch_progress (user_id, root_id, rel_path, position_s, duration_s, updated_at) VALUES (5, ?, 'Movies/Kept/k.mkv', 30, 7200, ?)", secondRoot, ts); err != nil {
		t.Fatalf("same path in another folder was refused: %v", err)
	}
	if _, err := dbm.Main.Exec("INSERT INTO watch_progress (user_id, root_id, rel_path, position_s, duration_s, updated_at) VALUES (5, '', 'Movies/Kept/k.mkv', 30, 7200, ?)", ts); err == nil {
		t.Fatal("a second row for the same user, folder and path was accepted")
	}
	var applied int
	if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM schema_migrations WHERE version = 7").Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("migration 0007 recorded %d times (%v)", applied, err)
	}
}

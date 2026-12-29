package db

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func filesContain(t *testing.T, dir string, needle string) []string {
	t.Helper()
	var hits []string
	for _, name := range []string{"vibarr.db", "vibarr.db-wal"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		if bytes.Contains(raw, []byte(needle)) {
			hits = append(hits, name)
		}
	}
	return hits
}

// Sealing a secret, changing it, or deleting its row must not leave the old plain text readable
// in the database file: before, the bytes stayed in freed space where `strings vibarr.db` (or
// anyone holding a copy or a backup of the file) could still read them.
func TestReplacedAndDeletedSecretsLeaveNoPlainTextInTheDatabaseFile(t *testing.T) {
	dir := t.TempDir()
	mainPath, actPath := filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db")
	ctx := context.Background()

	// An install from before secrets were sealed: plain-text rows written by the old version.
	m, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		for i := 0; i < 40; i++ {
			if _, err := tx.ExecContext(ctx, `INSERT INTO indexers (name, base_url, api_key, created_at, updated_at) VALUES (?, 'http://127.0.0.1:1', ?, 'now', 'now')`,
				fmt.Sprintf("idx%d", i), fmt.Sprintf("LEGACY-PLAIN-INDEXER-KEY-%04d", i)); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO webhooks (name, url, created_at, updated_at) VALUES (?, ?, 'now', 'now')`,
				fmt.Sprintf("hook%d", i), fmt.Sprintf("https://hooks.example.test/LEGACY-PLAIN-HOOK-TOKEN-%04d", i)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if len(filesContain(t, dir, "LEGACY-PLAIN-INDEXER-KEY-0007")) == 0 {
		t.Fatal("test setup: the plain-text key never reached the file")
	}

	// The next start seals them.
	m, err = Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	var sealed string
	if err := m.Main.QueryRowContext(ctx, `SELECT api_key FROM indexers WHERE name = 'idx7'`).Scan(&sealed); err != nil || !strings.HasPrefix(sealed, "v1:") {
		t.Fatalf("legacy key was not sealed: %q %v", sealed, err)
	}
	// A value written and then deleted while running.
	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('t', 'gone', '"DELETED-VALUE-MARKER-0001"', 'now')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE namespace = 't' AND key = 'gone'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	for _, needle := range []string{"LEGACY-PLAIN-INDEXER-KEY-", "LEGACY-PLAIN-HOOK-TOKEN-", "DELETED-VALUE-MARKER-0001"} {
		if hits := filesContain(t, dir, needle); len(hits) > 0 {
			t.Errorf("%q is still readable in %v after it was sealed or deleted", needle, hits)
		}
	}
}

// A database that an earlier version already sealed still carries the old plain text in freed
// space; the first start on this version rewrites the file once so it is gone.
func TestFirstStartClearsPlainTextAnEarlierVersionLeftInFreedSpace(t *testing.T) {
	dir := t.TempDir()
	mainPath, actPath := filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db")
	ctx := context.Background()
	m, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	// The earlier version: no zeroing of freed space, plain text written and then replaced.
	old, err := sql.Open("sqlite", SQLiteFileURI(mainPath, false)+"?_pragma=journal_mode(WAL)&_pragma=secure_delete(0)")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		if _, err := old.ExecContext(ctx, `INSERT INTO indexers (name, base_url, api_key, created_at, updated_at) VALUES (?, 'http://127.0.0.1:1', ?, 'now', 'now')`,
			fmt.Sprintf("idx%d", i), fmt.Sprintf("EARLIER-PLAIN-INDEXER-KEY-%04d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := old.ExecContext(ctx, `UPDATE indexers SET api_key = 'v1:' || hex(randomblob(48))`); err != nil {
		t.Fatal(err)
	}
	if _, err := old.ExecContext(ctx, `DELETE FROM schema_meta WHERE key = ?`, freedSpaceScrubbedKey); err != nil {
		t.Fatal(err)
	}
	if _, err := old.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if len(filesContain(t, dir, "EARLIER-PLAIN-INDEXER-KEY-")) == 0 {
		t.Skip("this SQLite build left no remnant to clear")
	}

	m, err = Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := m.Main.QueryRowContext(ctx, `SELECT COUNT(*) FROM indexers`).Scan(&rows); err != nil || rows != 40 {
		t.Fatalf("rows after the rewrite: %d %v", rows, err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if hits := filesContain(t, dir, "EARLIER-PLAIN-INDEXER-KEY-"); len(hits) > 0 {
		t.Errorf("plain text from the earlier version is still readable in %v", hits)
	}
}

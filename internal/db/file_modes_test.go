package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The databases and the write-ahead-log and shared-memory files SQLite creates beside them hold
// usernames, password hashes and session hashes: on a fresh install and on an install whose files
// were created world-readable, none of them may be readable by other local accounts.
func TestDatabaseFilesAndSidecarsAreOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes")
	}
	prevMask := setUmaskForTest(0o022)
	defer setUmaskForTest(prevMask)

	check := func(dir string) {
		t.Helper()
		for _, name := range []string{"vibarr.db", "vibarr.db-wal", "vibarr.db-shm", "activity.db", "activity.db-wal", "activity.db-shm", ".vibarr.key"} {
			info, err := os.Stat(filepath.Join(dir, name))
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			if perm := info.Mode().Perm(); perm&0o077 != 0 {
				t.Errorf("%s has mode %04o, want no group or other access", name, perm)
			}
		}
	}
	write := func(m *Manager) {
		t.Helper()
		ctx := context.Background()
		if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('t', 'k', '1', 'now') ON CONFLICT(namespace, key) DO UPDATE SET value_json = '2'")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := m.WriteActivity(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO events (type, ts) VALUES ('t', 'now')")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Fresh install: the config directory does not exist yet.
	fresh := filepath.Join(t.TempDir(), "config")
	m, err := Open(filepath.Join(fresh, "vibarr.db"), filepath.Join(fresh, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	write(m)
	check(fresh)
	if info, err := os.Stat(fresh); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Errorf("new config directory has mode %04o, want owner only", info.Mode().Perm())
	}
	_ = m.Close()

	// Existing install whose database files were left world-readable.
	old := t.TempDir()
	m, _, err = OpenWithRecovery(filepath.Join(old, "vibarr.db"), filepath.Join(old, "activity.db"), filepath.Join(old, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	_ = m.Close()
	for _, name := range []string{"vibarr.db", "activity.db"} {
		if err := os.Chmod(filepath.Join(old, name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, _, err = OpenWithRecovery(filepath.Join(old, "vibarr.db"), filepath.Join(old, "activity.db"), filepath.Join(old, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	write(m)
	check(old)
}

package db

import (
	"context"
	"path/filepath"
	"testing"
)

func scrubMarked(t *testing.T, m *Manager) bool {
	t.Helper()
	var n int
	if err := m.Main.QueryRow("SELECT COUNT(*) FROM schema_meta WHERE key = ?", freedSpaceScrubbedKey).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func TestServerStartLeavesDatabaseRewriteForLater(t *testing.T) {
	dir := t.TempDir()
	mainPath, actPath := filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db")
	m, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Main.Exec("DELETE FROM schema_meta WHERE key = ?", freedSpaceScrubbedKey); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	m, _, err = OpenWithRecovery(mainPath, actPath, filepath.Join(dir, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if scrubMarked(t, m) {
		t.Fatal("the full database rewrite ran before the server could answer")
	}

	ctx := context.Background()
	m.ScrubFreedSpace(ctx, func(string) (uint64, error) { return 1, nil })
	if scrubMarked(t, m) {
		t.Fatal("rewrite ran although the disk had no room for it")
	}
	m.ScrubFreedSpace(ctx, func(string) (uint64, error) { return 1 << 40, nil })
	if !scrubMarked(t, m) {
		t.Fatal("rewrite did not run with enough free space")
	}
}

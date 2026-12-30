package db_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func countBackups(t *testing.T, dir, prefix string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) && strings.HasSuffix(e.Name(), ".db") {
			n++
		}
	}
	return n
}

// Manual, assistant and pre-restore snapshots are full copies of the database. Without a limit a
// script or assistant pressing "back up" fills the config disk, so each kind keeps only its newest few.
func TestManualAndAssistantBackupsRotateOut(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	backups := filepath.Join(dir, "backups")

	// Older snapshots of other kinds must be left alone.
	if err := os.MkdirAll(backups, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"vibarr_auto_20200101_000000_aaaaaaaa.db", "vibarr_preupgrade_20200101_000000_bbbbbbbb.db", "vibarr_custom_20200101_000000.db"} {
		if err := os.WriteFile(filepath.Join(backups, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Leftovers from an earlier year sort first and must be the ones removed.
	for i := 0; i < 3; i++ {
		name := filepath.Join(backups, "vibarr_manual_20200101_00000"+string(rune('0'+i))+"_cccccccc.db")
		if err := os.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var last string
	for i := 0; i < db.KeptManualBackups+2; i++ {
		name, _, err := dbm.CreateVerifiedBackup(ctx, backups, "manual")
		if err != nil {
			t.Fatal(err)
		}
		last = name
	}
	for i := 0; i < db.KeptManualBackups+1; i++ {
		if _, _, err := dbm.CreateVerifiedBackup(ctx, backups, "mcp"); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < db.KeptPreRestoreBackups+1; i++ {
		if _, _, err := dbm.CreateVerifiedBackup(ctx, backups, "pre_restore"); err != nil {
			t.Fatal(err)
		}
	}

	if got := countBackups(t, backups, "vibarr_manual_"); got != db.KeptManualBackups {
		t.Fatalf("manual backups kept = %d, want %d", got, db.KeptManualBackups)
	}
	if got := countBackups(t, backups, "vibarr_mcp_"); got != db.KeptManualBackups {
		t.Fatalf("assistant backups kept = %d, want %d", got, db.KeptManualBackups)
	}
	if got := countBackups(t, backups, "vibarr_pre_restore_"); got != db.KeptPreRestoreBackups {
		t.Fatalf("pre-restore backups kept = %d, want %d", got, db.KeptPreRestoreBackups)
	}
	if _, err := os.Stat(filepath.Join(backups, last)); err != nil {
		t.Fatalf("newest manual backup was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(backups, "vibarr_manual_20200101_000002_cccccccc.db")); err == nil {
		t.Fatal("the oldest manual backups should have rotated out first")
	}
	for _, name := range []string{"vibarr_auto_20200101_000000_aaaaaaaa.db", "vibarr_preupgrade_20200101_000000_bbbbbbbb.db", "vibarr_custom_20200101_000000.db"} {
		if _, err := os.Stat(filepath.Join(backups, name)); err != nil {
			t.Fatalf("%s of another kind was removed: %v", name, err)
		}
	}
}

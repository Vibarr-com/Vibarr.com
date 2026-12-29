package db_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Starting an older Vibarr on a database a newer one upgraded is refused. The message must name the
// copy the newer one saved before upgrading and say how to put it back, not only "restore a backup".
func TestRefusingANewerDatabaseNamesThePreUpgradeCopy(t *testing.T) {
	mainPath, actPath, backupsDir, _ := seedRecoveryFixture(t)
	for _, old := range snapshotsIn(t, backupsDir, "vibarr_") {
		_ = os.Remove(filepath.Join(backupsDir, old))
	}
	keep := filepath.Join(backupsDir, "vibarr_preupgrade_20261201_100000_aaaaaaaa.db")
	copyFile(t, mainPath, keep)
	newer := filepath.Join(backupsDir, "vibarr_preupgrade_20261210_100000_bbbbbbbb.db")
	copyFile(t, mainPath, newer)
	setUserVersion(t, newer, db.MainSchemaVersion+2)
	setUserVersion(t, mainPath, db.MainSchemaVersion+3)

	dbm, _, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err == nil {
		_ = dbm.Close()
		t.Fatal("opened a database stamped with a newer schema version")
	}
	if !errors.Is(err, db.ErrDatabaseNewer) {
		t.Fatalf("got %v, want ErrDatabaseNewer", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, filepath.Base(keep)) {
		t.Fatalf("message does not name the pre-upgrade copy this version can open:\n%s", msg)
	}
	if strings.Contains(msg, filepath.Base(newer)) {
		t.Fatalf("message points at a copy this version cannot open either:\n%s", msg)
	}
	if !strings.Contains(msg, "vibarr.db-wal") {
		t.Fatalf("message does not say which files to move aside:\n%s", msg)
	}

	_ = os.Remove(keep)
	dbm, _, err = db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err == nil {
		_ = dbm.Close()
		t.Fatal("opened a database stamped with a newer schema version")
	}
	if strings.Contains(err.Error(), "vibarr_preupgrade_") {
		t.Fatalf("no usable copy exists, but the message names one:\n%s", err)
	}
}

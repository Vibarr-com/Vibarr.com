package db_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func userVersion(t *testing.T, path string) int {
	t.Helper()
	conn, err := sql.Open("sqlite", db.SQLiteFileURI(path, true))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var v int
	if err := conn.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func setUserVersion(t *testing.T, path string, v int) {
	t.Helper()
	conn, err := sql.Open("sqlite", db.SQLiteFileURI(path, false))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(fmt.Sprintf("PRAGMA user_version = %d", v)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
}

func snapshotsIn(t *testing.T, dir, prefix string) []string {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) && strings.HasSuffix(e.Name(), ".db") {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestOpenStampsSchemaVersionOnNewDatabase(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	dbm, _, err := db.OpenWithRecovery(mainPath, filepath.Join(dir, "activity.db"), filepath.Join(dir, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.Close()
	if got := userVersion(t, mainPath); got != db.MainSchemaVersion {
		t.Fatalf("user_version = %d, want %d", got, db.MainSchemaVersion)
	}
	if snaps := snapshotsIn(t, filepath.Join(dir, "backups"), "vibarr_preupgrade_"); len(snaps) != 0 {
		t.Fatalf("a brand-new database must not produce a pre-upgrade snapshot, got %v", snaps)
	}
}

// A database written by a newer build must be refused untouched: no migration, no quarantine, and no
// "recovery" from an older backup even when a verified one is available.
func TestOpenRefusesDatabaseFromNewerBuildWithoutChangingIt(t *testing.T) {
	mainPath, actPath, backupsDir, _ := seedRecoveryFixture(t)
	setUserVersion(t, mainPath, 99)
	before, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}

	dbm, _, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err == nil {
		_ = dbm.Close()
		t.Fatal("opened a database stamped with a newer schema version")
	}
	if !errors.Is(err, db.ErrDatabaseNewer) {
		t.Fatalf("got %v, want ErrDatabaseNewer", err)
	}
	after, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatalf("main database must stay in place: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("refusing a newer database must not modify it")
	}
	matches, _ := filepath.Glob(mainPath + ".corrupt-*")
	if len(matches) != 0 {
		t.Fatalf("a newer database is not corruption and must not be quarantined: %v", matches)
	}
}

// The first start of a build with a higher schema version snapshots the existing database before any
// migration touches it, and only once.
func TestOpenSnapshotsExistingDatabaseBeforeMigrating(t *testing.T) {
	mainPath, actPath, backupsDir, titles := seedRecoveryFixture(t)
	setUserVersion(t, mainPath, 0)
	for _, old := range snapshotsIn(t, backupsDir, "vibarr_") {
		if err := os.Remove(filepath.Join(backupsDir, old)); err != nil {
			t.Fatal(err)
		}
	}

	dbm, _, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.Close()
	snaps := snapshotsIn(t, backupsDir, "vibarr_preupgrade_")
	if len(snaps) != 1 {
		t.Fatalf("want exactly one pre-upgrade snapshot, got %v", snaps)
	}
	snapPath := filepath.Join(backupsDir, snaps[0])
	if got := userVersion(t, snapPath); got != 0 {
		t.Errorf("snapshot must hold the database as it was before migrating (user_version 0), got %d", got)
	}
	conn, err := sql.Open("sqlite", db.SQLiteFileURI(snapPath, true))
	if err != nil {
		t.Fatal(err)
	}
	var n int
	var check string
	if err := conn.QueryRow("SELECT COUNT(*) FROM titles").Scan(&n); err != nil || n != titles {
		t.Errorf("snapshot holds %d titles (err=%v), want %d", n, err, titles)
	}
	if err := conn.QueryRow("PRAGMA integrity_check").Scan(&check); err != nil || check != "ok" {
		t.Errorf("snapshot integrity_check = %q err=%v", check, err)
	}
	_ = conn.Close()
	if got := userVersion(t, mainPath); got != db.MainSchemaVersion {
		t.Errorf("live database user_version = %d, want %d", got, db.MainSchemaVersion)
	}

	// Already current: a second start adds no snapshot.
	dbm, _, err = db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.Close()
	if snaps := snapshotsIn(t, backupsDir, "vibarr_preupgrade_"); len(snaps) != 1 {
		t.Fatalf("second start must not snapshot again, got %v", snaps)
	}
}

// Restoring a snapshot taken by a newer build into a running server must be refused before any page of
// the live database is replaced.
func TestRestoreMainRefusesBackupFromNewerBuild(t *testing.T) {
	mainPath, actPath, backupsDir, titles := seedRecoveryFixture(t)
	snaps := snapshotsIn(t, backupsDir, "vibarr_auto_")
	if len(snaps) != 1 {
		t.Fatalf("fixture should hold one auto snapshot, got %v", snaps)
	}
	newer := filepath.Join(backupsDir, snaps[0])
	setUserVersion(t, newer, db.MainSchemaVersion+1)

	dbm, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	if _, err := dbm.Main.ExecContext(ctx, "DELETE FROM titles WHERE id > 10"); err != nil {
		t.Fatal(err)
	}

	if err := dbm.RestoreMain(ctx, newer); !errors.Is(err, db.ErrDatabaseNewer) {
		t.Fatalf("RestoreMain of a newer snapshot: got %v, want ErrDatabaseNewer", err)
	}
	var n int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM titles").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 10 || n == titles {
		t.Fatalf("live database was replaced by the refused snapshot: %d titles", n)
	}
}

func TestOpenKeepsOnlyTheNewestPreUpgradeSnapshots(t *testing.T) {
	mainPath, actPath, backupsDir, _ := seedRecoveryFixture(t)
	for i := 0; i < 4; i++ {
		setUserVersion(t, mainPath, 0)
		stale := filepath.Join(backupsDir, fmt.Sprintf("vibarr_preupgrade_2020010%d_000000_aaaaaaaa.db", i+1))
		if err := os.WriteFile(stale, []byte("older snapshot"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dbm, _, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.Close()
	snaps := snapshotsIn(t, backupsDir, "vibarr_preupgrade_")
	if len(snaps) != 2 {
		t.Fatalf("want the 2 newest pre-upgrade snapshots kept, got %v", snaps)
	}
	for _, name := range snaps {
		if strings.HasPrefix(name, "vibarr_preupgrade_20200101") || strings.HasPrefix(name, "vibarr_preupgrade_20200102") || strings.HasPrefix(name, "vibarr_preupgrade_20200103") {
			t.Errorf("an old snapshot was kept instead of a newer one: %s", name)
		}
	}
	if auto := snapshotsIn(t, backupsDir, "vibarr_auto_"); len(auto) != 1 {
		t.Errorf("pruning pre-upgrade snapshots must not touch other backups, auto=%v", auto)
	}
}

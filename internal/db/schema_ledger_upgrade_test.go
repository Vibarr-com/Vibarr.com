package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// writeDatabaseAtMigration creates a main database that has only the migrations up to last.
func writeDatabaseAtMigration(t *testing.T, path string, last int) {
	t.Helper()
	conn, err := sql.Open("sqlite", SQLiteFileURI(path, false))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	migs, err := loadEmbeddedMigrations("main")
	if err != nil {
		t.Fatal(err)
	}
	mustExec(createMigrationsLedgerSQL)
	for _, mig := range migs {
		if mig.Version > last {
			break
		}
		mustExec(mig.SQL)
		mustExec("INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (?, ?, ?, '2026-12-18T00:00:00Z')",
			mig.Version, mig.Name, mig.Checksum)
	}
	mustExec(fmt.Sprintf("PRAGMA user_version = %d", MainSchemaVersion))
}

func recordFutureMigration(t *testing.T, path string) {
	t.Helper()
	conn, err := sql.Open("sqlite", SQLiteFileURI(path, false))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec("INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (9999, '9999_future', 'x', '2027-01-01T00:00:00Z')"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("INSERT OR REPLACE INTO schema_compat (key, value) VALUES ('min_reader', 9999)"); err != nil && !isMissingSchemaErr(err) {
		t.Fatal(err)
	}
}

func preUpgradeCopies(t *testing.T, dir string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, "vibarr_"+preUpgradeBackupLabel+"_*.db"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestPendingMigrationsTakeASafetyCopyWithoutASchemaVersionChange(t *testing.T) {
	dir := t.TempDir()
	mainPath, actPath, backups := filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"), filepath.Join(dir, "backups")
	writeDatabaseAtMigration(t, mainPath, 16)

	for start := 1; start <= 2; start++ {
		dbm, _, err := OpenWithRecovery(mainPath, actPath, backups)
		if err != nil {
			t.Fatal(err)
		}
		_ = dbm.Close()
		if copies := preUpgradeCopies(t, backups); len(copies) != 1 {
			t.Fatalf("after start %d: want exactly one pre-upgrade copy, got %v", start, copies)
		}
	}

	conn, err := sql.Open("sqlite", SQLiteFileURI(preUpgradeCopies(t, backups)[0], true))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var applied int
	if err := conn.QueryRow("SELECT MAX(version) FROM schema_migrations").Scan(&applied); err != nil || applied != 16 {
		t.Fatalf("copy is at migration %d (err=%v), want 16", applied, err)
	}
}

// newerMigrationBackup returns a live database and a copy of it that records a later migration.
func newerMigrationBackup(t *testing.T) (dbm *Manager, backups, snap string) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	backups = filepath.Join(dir, "backups")
	name, _, err := dbm.CreateVerifiedBackup(context.Background(), backups, preUpgradeBackupLabel)
	if err != nil {
		t.Fatal(err)
	}
	snap = filepath.Join(backups, name)
	if hint := downgradeHint(dbm.mainPath, backups); !strings.Contains(hint, name) {
		t.Fatalf("hint does not name a copy this version can open: %q", hint)
	}
	recordFutureMigration(t, snap)
	return dbm, backups, snap
}

func TestBackupCheckRefusesNewerMigration(t *testing.T) {
	_, _, snap := newerMigrationBackup(t)
	conn, err := sql.Open("sqlite", SQLiteFileURI(snap, true))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	err = CheckSnapshotCompatibility(context.Background(), conn)
	if !errors.Is(err, ErrDatabaseNewer) {
		t.Fatalf("got %v, want ErrDatabaseNewer", err)
	}
	if !strings.Contains(err.Error(), "migration 9999") || strings.Contains(err.Error(), "schema version") {
		t.Fatalf("message must name the migration as a migration: %v", err)
	}
}

func TestDowngradeHintSkipsCopyWithNewerMigration(t *testing.T) {
	dbm, backups, _ := newerMigrationBackup(t)
	if hint := downgradeHint(dbm.mainPath, backups); hint != "" {
		t.Fatalf("hint names a copy this version cannot open: %q", hint)
	}
}

func TestRestoreRefusesNewerMigrationBeforeReplacingData(t *testing.T) {
	ctx := context.Background()
	dbm, _, snap := newerMigrationBackup(t)
	if err := dbm.RestoreMain(ctx, snap); !errors.Is(err, ErrDatabaseNewer) {
		t.Fatalf("got %v, want ErrDatabaseNewer", err)
	}
	var future int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version = 9999").Scan(&future); err != nil || future != 0 {
		t.Fatalf("the refused backup replaced the live database (future=%d err=%v)", future, err)
	}
}

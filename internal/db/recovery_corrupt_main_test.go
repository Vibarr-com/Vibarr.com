package db_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestOpenWithRecoveryRestoresCorruptMainFromVerifiedBackupAndQuarantines(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	// 1. Seed a valid database with a user, session, invite, and title, then create a verified backup.
	dbm, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	ctx := context.Background()
	_, err = dbm.Main.ExecContext(ctx, "INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', '2026-12-12T00:00:00Z')")
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}
	_, err = dbm.Main.ExecContext(ctx, "INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES ('tok1', 1, '2026-12-12T00:00:00Z', '2026-12-13T00:00:00Z')")
	if err != nil {
		t.Fatalf("seed session: %v", err)
	}
	_, err = dbm.Main.ExecContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'Arrival', 2016, '2026-12-12T00:00:00Z', '2026-12-12T00:00:00Z')")
	if err != nil {
		t.Fatalf("seed title: %v", err)
	}
	backupName, _, err := dbm.CreateVerifiedBackup(ctx, backupsDir, "auto")
	if err != nil {
		t.Fatalf("CreateVerifiedBackup: %v", err)
	}
	_ = dbm.Close()

	// Also drop a newer CORRUPT .db file in backupsDir to verify recovery skips bad backups and picks the valid one.
	if err := os.WriteFile(filepath.Join(backupsDir, "zzz_corrupt.db"), []byte("not a sqlite file at all"), 0o600); err != nil {
		t.Fatalf("write corrupt backup: %v", err)
	}

	// 2. Corrupt both main.db and activity.db on disk (simulating power-loss/bad NAS write).
	if err := os.WriteFile(mainPath, []byte("THIS IS NOT A VALID SQLITE DATABASE FILE"), 0o600); err != nil {
		t.Fatalf("corrupt main: %v", err)
	}
	if err := os.WriteFile(actPath, []byte("CORRUPT ACTIVITY DB"), 0o600); err != nil {
		t.Fatalf("corrupt activity: %v", err)
	}

	// 3. OpenWithRecovery must quarantine both, restore main.db from verified backup, revoke sessions, and recreate activity.db.
	recovered, rep, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatalf("OpenWithRecovery failed: %v", err)
	}
	defer recovered.Close()

	if !rep.MainRecovered || rep.MainRestoredFrom != backupName || rep.MainQuarantine == "" {
		t.Fatalf("unexpected main recovery report: %+v (want restored from %s)", rep, backupName)
	}
	if !rep.ActivityRecovered || rep.ActivityQuarant == "" {
		t.Fatalf("expected activity recovery report, got %+v", rep)
	}
	if _, err := os.Stat(rep.MainQuarantine); err != nil {
		t.Fatalf("quarantined corrupt main db missing: %v", err)
	}
	if _, err := os.Stat(rep.ActivityQuarant); err != nil {
		t.Fatalf("quarantined corrupt activity db missing: %v", err)
	}

	var title string
	if err := recovered.Main.QueryRowContext(ctx, "SELECT title FROM titles WHERE year = 2016").Scan(&title); err != nil || title != "Arrival" {
		t.Fatalf("expected restored title 'Arrival', got %q err=%v", title, err)
	}
	var sessCount int
	if err := recovered.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions").Scan(&sessCount); err != nil || sessCount != 0 {
		t.Fatalf("expected old sessions revoked after recovery, got %d err=%v", sessCount, err)
	}
}

func TestOpenWithRecoveryFailsClosedWithoutVerifiedBackup(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "empty-backups")

	if err := os.WriteFile(mainPath, []byte("CORRUPT_NO_BACKUP"), 0o600); err != nil {
		t.Fatalf("corrupt main: %v", err)
	}
	if _, _, err := db.OpenWithRecovery(mainPath, actPath, backupsDir); err == nil {
		t.Fatal("expected OpenWithRecovery to fail closed when main.db is corrupt and no verified backup exists")
	}
	// Original corrupt file must stay untouched when no recovery is possible.
	b, err := os.ReadFile(mainPath)
	if err != nil || string(b) != "CORRUPT_NO_BACKUP" {
		t.Fatalf("corrupt file should remain intact without backup, got %q err=%v", string(b), err)
	}
}

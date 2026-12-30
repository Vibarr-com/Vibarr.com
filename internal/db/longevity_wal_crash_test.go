package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSchemaUpgradeRollsBackAtomicallyOnMidMigrationFailure(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")

	// Seed an older user_version=0 database missing migrated columns on users, plus a schedules
	// table whose old CHECK triggers migrateSchedulesTaskCheck while missing running_until so
	// the migration fails partway through.
	raw, err := sql.Open("sqlite", SQLiteFileURI(mainPath, false))
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	seed := `
		CREATE TABLE users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT UNIQUE NOT NULL,
			password_hash TEXT NOT NULL,
			role TEXT NOT NULL DEFAULT 'owner',
			created_at TEXT NOT NULL
		);
		INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', '2025-01-01T00:00:00Z');
		CREATE TABLE schedules (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			task TEXT NOT NULL UNIQUE CHECK (task IN ('disk_sweep','swaparr_sweep','verified_backup','smart_cleanup','creator_sync')),
			enabled INTEGER NOT NULL DEFAULT 1,
			next_run_at TEXT NOT NULL DEFAULT ''
		);
	`
	if _, err := raw.Exec(seed); err != nil {
		_ = raw.Close()
		t.Fatalf("seed legacy db: %v", err)
	}
	_ = raw.Close()

	// Opening must fail because the late schedules rebuild fails.
	if dbm, err := Open(mainPath, actPath); err == nil {
		_ = dbm.Close()
		t.Fatalf("expected Open to fail on broken schedules migration")
	}

	// Verify the failed upgrade rolled back completely: users must NOT have partially added
	// columns (like recovery_key_hash), and user_version must remain 0.
	checkDB, err := sql.Open("sqlite", SQLiteFileURI(mainPath, true))
	if err != nil {
		t.Fatalf("reopen raw db: %v", err)
	}
	defer checkDB.Close()

	var userVer int
	if err := checkDB.QueryRow("PRAGMA user_version").Scan(&userVer); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if userVer != 0 {
		t.Fatalf("user_version = %d after failed migration, want 0", userVer)
	}

	rows, err := checkDB.Query("PRAGMA table_info(users)")
	if err != nil {
		t.Fatalf("table_info(users): %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info: %v", err)
		}
		if name == "recovery_key_hash" {
			t.Fatalf("database was left half-migrated: users.recovery_key_hash persisted after mid-migration failure")
		}
	}
}

func TestSQLiteSafetyPragmasAndAtomicTransactions(t *testing.T) {
	dir := t.TempDir()
	dbm, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer dbm.Close()

	checkPragmas := func(label string, conn *sql.DB, wantSync int64) {
		t.Helper()
		var mode string
		if err := conn.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || !strings.EqualFold(mode, "wal") {
			t.Errorf("%s journal_mode = %q (%v), want wal", label, mode, err)
		}
		intPragmas := map[string]int64{
			"foreign_keys":       1,
			"busy_timeout":       5000,
			"journal_size_limit": 67108864,
			"synchronous":        wantSync,
			"secure_delete":      1,
			"mmap_size":          0,
			"wal_autocheckpoint": SQLiteWALAutoCheckpoint,
		}
		for p, want := range intPragmas {
			var got int64
			if err := conn.QueryRow("PRAGMA " + p).Scan(&got); err != nil {
				t.Errorf("%s PRAGMA %s error: %v", label, p, err)
			} else if got != want {
				t.Errorf("%s PRAGMA %s = %d, want %d", label, p, got, want)
			}
		}
	}
	checkPragmas("main", dbm.Main, 2)         // FULL
	checkPragmas("activity", dbm.Activity, 1) // NORMAL
	checkPragmas("cache", dbm.Cache, 1)       // NORMAL

	ctx := context.Background()
	// Verify foreign_keys enforcement rejects orphan slot rows.
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO slots (title_id, label, created_at, updated_at) VALUES (999999, '4K', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')")
		return err
	})
	if err == nil {
		t.Fatalf("expected foreign key violation when inserting orphan slot")
	}

	// Verify WriteMain rolls back atomically on error.
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'atomic_probe', '\"1\"', '2026-01-01T00:00:00Z')"); err != nil {
			return err
		}
		return sql.ErrTxDone
	})
	var count int
	if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM settings WHERE key = 'atomic_probe'").Scan(&count); err != nil {
		t.Fatalf("count atomic_probe: %v", err)
	}
	if count != 0 {
		t.Fatalf("WriteMain left %d row(s) after rollback, want 0", count)
	}

	// Verify WriteActivity rolls back atomically on error.
	_ = dbm.WriteActivity(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO events (ts, type, level, payload_json) VALUES ('2026-01-01T00:00:00Z', 'probe.atomic', 'info', '{}')"); err != nil {
			return err
		}
		return sql.ErrTxDone
	})
	if err := dbm.Activity.QueryRow("SELECT COUNT(*) FROM events WHERE type = 'probe.atomic'").Scan(&count); err != nil {
		t.Fatalf("count probe.atomic: %v", err)
	}
	if count != 0 {
		t.Fatalf("WriteActivity left %d row(s) after rollback, want 0", count)
	}
}

func TestWALCheckpointAndCloseTruncateWALFiles(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	ctx := context.Background()
	payload := strings.Repeat("x", 8192)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for i := 0; i < 60; i++ {
			if _, err := tx.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('waltest', ?, ?, '2026-01-01T00:00:00Z')",
				string(rune('a'+i%26))+strings.Repeat("k", i+1), `"`+payload+`"`); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		_ = dbm.Close()
		t.Fatalf("seed WAL writes: %v", err)
	}

	if before := fileSizeBytes(mainPath + "-wal"); before == 0 {
		_ = dbm.Close()
		t.Fatalf("expected non-empty -wal file before checkpoint")
	}

	ckpt := dbm.CheckpointAndOptimize(ctx)
	if !ckpt.OK || ckpt.Main == nil || ckpt.Main.Error != "" {
		_ = dbm.Close()
		t.Fatalf("CheckpointAndOptimize failed: %+v", ckpt)
	}
	if ckpt.Main.WALBytesAfter != 0 {
		_ = dbm.Close()
		t.Fatalf("WALBytesAfter = %d, want 0 after TRUNCATE checkpoint", ckpt.Main.WALBytesAfter)
	}

	// Write again and verify Close() also checkpoints & truncates the WAL cleanly.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT OR REPLACE INTO settings (namespace, key, value_json, updated_at) VALUES ('waltest', 'after_ckpt', '\"ok\"', '2026-01-01T00:00:00Z')")
		return err
	}); err != nil {
		_ = dbm.Close()
		t.Fatalf("post-checkpoint write: %v", err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if afterClose := fileSizeBytes(mainPath + "-wal"); afterClose != 0 {
		t.Fatalf("main -wal size after clean Close() = %d bytes, want 0", afterClose)
	}
}

func TestOpenWithRecoveryQuarantinesCorruptMainAndRestoresBackup(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', '2026-01-01T00:00:00Z')"); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES ('tok1', 1, '2026-01-01T00:00:00Z', '2099-01-01T00:00:00Z')"); err != nil {
			return err
		}
		return nil
	}); err != nil {
		_ = dbm.Close()
		t.Fatalf("seed user: %v", err)
	}
	if _, _, err := dbm.CreateVerifiedBackup(ctx, backupsDir, "scheduled"); err != nil {
		_ = dbm.Close()
		t.Fatalf("CreateVerifiedBackup: %v", err)
	}
	_ = dbm.Close()

	// Corrupt vibarr.db on disk to simulate power-loss corruption.
	if err := os.WriteFile(mainPath, []byte("NOT A VALID SQLITE DATABASE HEADER CORRUPT BYTES"), 0o600); err != nil {
		t.Fatalf("corrupt main db: %v", err)
	}

	recovered, rep, err := OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatalf("OpenWithRecovery: %v", err)
	}
	defer recovered.Close()

	if !rep.MainRecovered || rep.MainQuarantine == "" || rep.MainRestoredFrom == "" {
		t.Fatalf("expected recovery report with quarantine and backup source, got %+v", rep)
	}
	if _, err := os.Stat(rep.MainQuarantine); err != nil {
		t.Fatalf("quarantined corrupt db file missing at %s: %v", rep.MainQuarantine, err)
	}

	var check string
	if err := recovered.Main.QueryRow("PRAGMA quick_check").Scan(&check); err != nil || check != "ok" {
		t.Fatalf("restored DB quick_check = %q (%v), want ok", check, err)
	}
	var username string
	if err := recovered.Main.QueryRow("SELECT username FROM users WHERE id = 1").Scan(&username); err != nil || username != "owner" {
		t.Fatalf("restored owner = %q (%v), want owner", username, err)
	}
	var sessCount int
	if err := recovered.Main.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&sessCount); err != nil || sessCount != 0 {
		t.Fatalf("sessions after crash recovery restore = %d (%v), want 0 (revoked)", sessCount, err)
	}
}

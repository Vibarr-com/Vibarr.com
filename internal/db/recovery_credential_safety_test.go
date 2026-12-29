package db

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
	"time"
)

func TestAutomaticBootRecoveryRevokesCredentialsBeforePublication(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	// Seed owner + active session + active API key before creating a verified backup.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		now := "2026-12-01T00:00:00Z"
		if _, e := tx.ExecContext(ctx,
			`INSERT INTO users (username, password_hash, role, created_at) VALUES ('recowner', 'hash', 'owner', ?)`, now); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx,
			`INSERT INTO sessions (token_hash, user_id, expires_at, created_at)
			 VALUES ('live-session-hash', (SELECT id FROM users WHERE username = 'recowner'), '2099-01-01T00:00:00Z', ?)`, now); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx,
			`INSERT INTO api_keys (user_id, name, prefix, key_hash, scopes, created_at)
			 VALUES ((SELECT id FROM users WHERE username = 'recowner'), 'Old Key', 'vbr_old', 'old-key-hash', 'read,write', ?)`, now); e != nil {
			return e
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := dbm.CreateVerifiedBackup(ctx, backupsDir, "auto"); err != nil {
		t.Fatalf("CreateVerifiedBackup: %v", err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}

	// Corrupt the live main database so automatic boot recovery must trigger.
	if err := os.WriteFile(mainPath, []byte("corrupted-header-not-sqlite-data"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Case A: simulate a crash immediately BEFORE publishing the staged recovery copy.
	// Also inspect the staged file inside the hook to prove credentials are ALREADY revoked
	// on disk prior to os.Rename (so a crash 1 microsecond AFTER rename is equally safe!).
	prevHook := beforeRecoveryPublishHook
	t.Cleanup(func() { beforeRecoveryPublishHook = prevHook })
	hookRan := false
	beforeRecoveryPublishHook = func(stagedPath string) error {
		hookRan = true
		stagedConn, oerr := sql.Open("sqlite", SQLiteFileURI(stagedPath, true))
		if oerr != nil {
			t.Fatalf("open staged recovery copy: %v", oerr)
		}
		defer stagedConn.Close()
		var sessCount, keyCount int
		if err := stagedConn.QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions").Scan(&sessCount); err != nil {
			t.Fatalf("count staged sessions: %v", err)
		}
		if err := stagedConn.QueryRowContext(ctx, "SELECT COUNT(*) FROM api_keys").Scan(&keyCount); err != nil {
			t.Fatalf("count staged api_keys: %v", err)
		}
		if sessCount != 0 || keyCount != 0 {
			t.Fatalf("staged recovery file before os.Rename still contains active credentials: sessions=%d api_keys=%d", sessCount, keyCount)
		}
		var jmode string
		if err := stagedConn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&jmode); err != nil || !strings.EqualFold(jmode, "delete") {
			t.Fatalf("staged recovery file journal_mode = %q (err=%v), want delete", jmode, err)
		}
		for _, sfx := range []string{"-wal", "-shm"} {
			if _, serr := os.Stat(stagedPath + sfx); !errors.Is(serr, os.ErrNotExist) {
				t.Fatalf("staged recovery sidecar %s still present before publication", sfx)
			}
		}
		return errors.New("simulated crash immediately before publishing recovered db")
	}

	if _, _, err := OpenWithRecovery(mainPath, actPath, backupsDir); err == nil {
		t.Fatal("expected OpenWithRecovery to fail on injected pre-publish crash")
	}
	if !hookRan {
		t.Fatal("expected beforeRecoveryPublishHook to execute")
	}
	// Verify mainPath is STILL corrupt (was NOT prematurely replaced before the crash).
	rawAfterCrash, _ := os.ReadFile(mainPath)
	if string(rawAfterCrash) != "corrupted-header-not-sqlite-data" {
		t.Fatalf("mainPath was unexpectedly modified before pre-publish crash")
	}

	// Case B: retry boot cleanly after the crash; recovery publishes the sanitized copy and leaves zero credentials.
	beforeRecoveryPublishHook = nil
	recovered, rep, err := OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatalf("OpenWithRecovery retry failed: %v", err)
	}
	defer recovered.Close()
	if !rep.MainRecovered {
		t.Fatalf("expected MainRecovered=true, got %+v", rep)
	}
	var sessCount, keyCount int
	if err := recovered.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions").Scan(&sessCount); err != nil {
		t.Fatal(err)
	}
	if err := recovered.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM api_keys").Scan(&keyCount); err != nil {
		t.Fatal(err)
	}
	if sessCount != 0 || keyCount != 0 {
		t.Fatalf("recovered db contains unrevoked credentials: sessions=%d api_keys=%d", sessCount, keyCount)
	}
	// Simulate immediate post-publication crash & cold reopen (no recovery branch runs on next boot):
	// historical sessions & API keys must still be completely absent.
	if err := recovered.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, rep2, err := OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatalf("cold reopen after recovery: %v", err)
	}
	defer reopened.Close()
	if rep2.MainRecovered {
		t.Fatal("second boot after recovery should open healthy db without re-entering recovery")
	}
	if err := reopened.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions").Scan(&sessCount); err != nil {
		t.Fatal(err)
	}
	if err := reopened.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM api_keys").Scan(&keyCount); err != nil {
		t.Fatal(err)
	}
	if sessCount != 0 || keyCount != 0 {
		t.Fatalf("cold reopened db after recovery contains credentials: sessions=%d api_keys=%d", sessCount, keyCount)
	}
}

func TestAutomaticBootRecoveryRejectsNewerSchemaBackupUntouched(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, `INSERT INTO users (username, password_hash, role, created_at) VALUES ('futureowner', 'h', 'owner', '2026-12-01T00:00:00Z')`)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	snapName, _, err := dbm.CreateVerifiedBackup(ctx, backupsDir, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}

	// Stamp the backup as written by a newer Vibarr build (MainSchemaVersion + 1).
	snapPath := filepath.Join(backupsDir, snapName)
	conn, err := sql.Open("sqlite", SQLiteFileURI(snapPath, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", MainSchemaVersion+1)); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	beforeBytes, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatal(err)
	}

	// Corrupt mainPath and run OpenWithRecovery: the newer-schema backup MUST be refused untouched.
	if err := os.WriteFile(mainPath, []byte("corrupt-main-db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OpenWithRecovery(mainPath, actPath, backupsDir); err == nil {
		t.Fatal("expected OpenWithRecovery to refuse a backup stamped with a newer schema version")
	}
	// Verify PrepareStagedRestoreSnapshot directly also refuses a newer-schema database untouched.
	if err := PrepareStagedRestoreSnapshot(ctx, snapPath); !errors.Is(err, ErrDatabaseNewer) {
		t.Fatalf("PrepareStagedRestoreSnapshot(newer) = %v, want ErrDatabaseNewer", err)
	}
	afterBytes, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("newer-schema backup file was mutated when it should have been refused untouched")
	}
}

func TestAutomaticBootRecoveryFailsOnSidecarQuarantineError(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, `INSERT INTO users (username, password_hash, role, created_at) VALUES ('sidecarowner', 'h', 'owner', '2026-12-01T00:00:00Z')`)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := dbm.CreateVerifiedBackup(ctx, backupsDir, "auto"); err != nil {
		t.Fatal(err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}

	// Truncate main DB to 0 bytes (triggers automatic recovery directly) and plant an orphaned
	// -wal sidecar that cannot be quarantined.
	if err := os.WriteFile(mainPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainPath+"-wal", []byte("stale-wal-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	prevRename := quarantineRename
	t.Cleanup(func() { quarantineRename = prevRename })
	quarantineRename = func(oldpath, newpath string) error {
		if strings.HasSuffix(oldpath, "-wal") {
			return errors.New("simulated locked -wal sidecar")
		}
		return os.Rename(oldpath, newpath)
	}

	if _, _, err := OpenWithRecovery(mainPath, actPath, backupsDir); err == nil {
		t.Fatal("expected OpenWithRecovery to fail when -wal sidecar cannot be quarantined")
	}
	// Neither mainPath nor its -wal should have been overwritten by the recovery copy.
	gotMain, err := os.ReadFile(mainPath)
	if err != nil || len(gotMain) != 0 {
		t.Fatalf("mainPath modified despite sidecar quarantine failure: err=%v len=%d", err, len(gotMain))
	}
	if _, err := os.Stat(mainPath + ".recovering.tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged .recovering.tmp was not cleaned up on quarantine failure: %v", err)
	}
}

func TestAutomaticBootRecoveryRefusesFreshInitOrDowngradeWhenNewerBackupExists(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, `INSERT INTO users (username, password_hash, role, created_at) VALUES ('newerowner', 'h', 'owner', '2026-12-01T00:00:00Z')`)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	olderSnap, _, err := dbm.CreateVerifiedBackup(ctx, backupsDir, "older")
	if err != nil {
		t.Fatal(err)
	}
	newerSnap, _, err := dbm.CreateVerifiedBackup(ctx, backupsDir, "newer")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}

	// Stamp newerSnap with MainSchemaVersion+1 and ensure its mtime is strictly newer than olderSnap.
	olderPath := filepath.Join(backupsDir, olderSnap)
	newerPath := filepath.Join(backupsDir, newerSnap)
	conn, err := sql.Open("sqlite", SQLiteFileURI(newerPath, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", MainSchemaVersion+1)); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	t0 := os.FileInfo(nil)
	if fi, err := os.Stat(olderPath); err == nil {
		t0 = fi
		_ = os.Chtimes(newerPath, fi.ModTime().Add(2*time.Minute), fi.ModTime().Add(2*time.Minute))
	}
	_ = t0

	// Case 1: corrupt main DB with BOTH an older compatible backup (2 min older) and a newer schema backup.
	// Boot recovery must NOT silently downgrade to the older backup.
	if err := os.WriteFile(mainPath, []byte("corrupt-db-with-newer-and-older"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OpenWithRecovery(mainPath, actPath, backupsDir); !errors.Is(err, ErrDatabaseNewer) {
		t.Fatalf("corrupt main with newer+older backups = %v, want ErrDatabaseNewer", err)
	}

	// Remove the older backup so ONLY the valid newer-schema backup remains.
	if err := os.Remove(olderPath); err != nil {
		t.Fatal(err)
	}

	// Case 2: missing main DB alongside a valid newer-schema backup MUST refuse with ErrDatabaseNewer
	// and MUST NOT silently initialize a fresh empty database.
	if err := os.Remove(mainPath); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(mainPath + "-wal")
	_ = os.Remove(mainPath + "-shm")
	if _, _, err := OpenWithRecovery(mainPath, actPath, backupsDir); !errors.Is(err, ErrDatabaseNewer) {
		t.Fatalf("missing main with newer backup = %v, want ErrDatabaseNewer", err)
	}
	if _, err := os.Stat(mainPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing main DB was unexpectedly created alongside newer backup: stat err=%v", err)
	}

	// Case 3: zero-length main DB alongside a valid newer-schema backup MUST also refuse with ErrDatabaseNewer
	// and leave the file untouched.
	if err := os.WriteFile(mainPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OpenWithRecovery(mainPath, actPath, backupsDir); !errors.Is(err, ErrDatabaseNewer) {
		t.Fatalf("empty main with newer backup = %v, want ErrDatabaseNewer", err)
	}
	if fi, err := os.Stat(mainPath); err != nil || fi.Size() != 0 {
		t.Fatalf("empty main DB was modified alongside newer backup: err=%v size=%d", err, fi.Size())
	}
}

func TestVaultRotationAndVerifiedBackupPropagateSyncDirErrors(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	prevSync := syncDirHook
	t.Cleanup(func() { syncDirHook = prevSync })

	// 1. Vault key rotation must fail BEFORE committing wrapped DEK when staging directory sync fails.
	syncDirHook = func(string) error { return errors.New("injected vault syncDir failure") }
	var newKEK [32]byte
	for i := range newKEK {
		newKEK[i] = byte(i + 7)
	}
	if err := dbm.RotateVaultKey(ctx, newKEK); err == nil {
		t.Fatal("expected RotateVaultKey to fail when directory sync fails")
	}

	// 2. Verified backup publication must propagate directory sync errors.
	if _, _, err := dbm.CreateVerifiedBackup(ctx, backupsDir, "syncfail"); err == nil {
		t.Fatal("expected CreateVerifiedBackup to fail when backups directory sync fails")
	}
	syncDirHook = prevSync

	// 3. Reopening with original key still works cleanly after aborted rotation.
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("reopen after failed vault syncDir: %v", err)
	}
	_ = reopened.Close()
}

func TestQuarantineIncludesRollbackJournalSidecar(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "vibarr.db")
	if err := os.WriteFile(dbPath, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath+"-journal", []byte("stale-rollback-journal"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Locked -journal must fail quarantine and leave main file untouched.
	prevRename := quarantineRename
	t.Cleanup(func() { quarantineRename = prevRename })
	quarantineRename = func(oldpath, newpath string) error {
		if strings.HasSuffix(oldpath, "-journal") {
			return errors.New("simulated locked -journal")
		}
		return os.Rename(oldpath, newpath)
	}
	if _, err := quarantineSQLiteFiles(dbPath); err == nil {
		t.Fatal("expected quarantineSQLiteFiles to fail on locked -journal")
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("main db should still exist after failed -journal quarantine: %v", err)
	}

	// Normal quarantine must move -journal alongside the main db.
	quarantineRename = prevRename
	qBase, err := quarantineSQLiteFiles(dbPath)
	if err != nil {
		t.Fatalf("quarantineSQLiteFiles: %v", err)
	}
	if _, err := os.Stat(dbPath + "-journal"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale -journal still present after quarantine: %v", err)
	}
	if _, err := os.Stat(qBase + "-journal"); err != nil {
		t.Fatalf("quarantined -journal missing at %s-journal: %v", qBase, err)
	}
}

func TestAutomaticBootRecoveryFailsClosedOnCandidateInfoAndInterruptedUsersProbe(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, `INSERT INTO users (username, password_hash, role, created_at) VALUES ('probeowner', 'h', 'owner', '2026-12-01T00:00:00Z')`)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	olderSnap, _, err := dbm.CreateVerifiedBackup(ctx, backupsDir, "older")
	if err != nil {
		t.Fatal(err)
	}
	newerSnap, _, err := dbm.CreateVerifiedBackup(ctx, backupsDir, "newer")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}
	olderPath := filepath.Join(backupsDir, olderSnap)
	newerPath := filepath.Join(backupsDir, newerSnap)
	if fi, err := os.Stat(olderPath); err == nil {
		_ = os.Chtimes(newerPath, fi.ModTime().Add(2*time.Minute), fi.ModTime().Add(2*time.Minute))
	}

	// Case 1: candidate de.Info() fails with transient I/O error on newerSnap.
	// Must refuse fresh init (missing/empty) AND refuse older fallback (corrupt).
	prevInfo := backupInfoHook
	t.Cleanup(func() { backupInfoHook = prevInfo })
	backupInfoHook = func(de os.DirEntry) (os.FileInfo, error) {
		if de.Name() == newerSnap {
			return nil, errors.New("simulated transient stat I/O error")
		}
		return prevInfo(de)
	}

	for _, mode := range []string{"missing", "empty", "corrupt"} {
		switch mode {
		case "missing":
			_ = os.Remove(mainPath)
		case "empty":
			if err := os.WriteFile(mainPath, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		case "corrupt":
			if err := os.WriteFile(mainPath, []byte("corrupt-info-err"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := OpenWithRecovery(mainPath, actPath, backupsDir); err == nil {
			t.Fatalf("mode=%s: expected OpenWithRecovery to fail closed on candidate Info() error", mode)
		}
		if mode == "missing" {
			if _, serr := os.Stat(mainPath); !errors.Is(serr, os.ErrNotExist) {
				t.Fatalf("mode=missing: main DB unexpectedly initialized on candidate Info() error: %v", serr)
			}
		}
	}
	backupInfoHook = prevInfo

	// Case 2: users-table probe fails with an operational/interrupted error (NOT sql.ErrNoRows)
	// ONLY on newerSnap (olderSnap remains fully verifiable). Must be classified as
	// backupVerifiedIOError (NOT corrupt), refusing fresh init and refusing fallback to olderSnap.
	prevUsers := verifyUsersQueryHook
	t.Cleanup(func() { verifyUsersQueryHook = prevUsers })
	verifyUsersQueryHook = func(qctx context.Context, conn *sql.DB) (string, error) {
		var seq int
		var name, file string
		if err := conn.QueryRowContext(qctx, "PRAGMA database_list").Scan(&seq, &name, &file); err == nil {
			if filepath.Base(file) == filepath.Base(newerPath) {
				return "", errors.New("SQLITE_INTERRUPT: query interrupted")
			}
		}
		var tbl string
		err := conn.QueryRowContext(qctx, "SELECT name FROM sqlite_master WHERE type='table' AND name='users'").Scan(&tbl)
		return tbl, err
	}
	for _, mode := range []string{"missing", "empty", "corrupt"} {
		switch mode {
		case "missing":
			_ = os.Remove(mainPath)
		case "empty":
			if err := os.WriteFile(mainPath, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		case "corrupt":
			if err := os.WriteFile(mainPath, []byte("corrupt-users-probe"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := OpenWithRecovery(mainPath, actPath, backupsDir); err == nil {
			t.Fatalf("mode=%s: expected OpenWithRecovery to fail closed on interrupted users-table probe", mode)
		}
		if mode == "missing" {
			if _, serr := os.Stat(mainPath); !errors.Is(serr, os.ErrNotExist) {
				t.Fatalf("mode=missing: main DB unexpectedly initialized on interrupted users-table probe: %v", serr)
			}
		}
	}
	verifyUsersQueryHook = prevUsers

	// Case 3: a future schema backup (MainSchemaVersion+1) whose users table was renamed MUST
	// still return ErrDatabaseNewer (schema check runs BEFORE users-table probe).
	conn, err := sql.Open("sqlite", SQLiteFileURI(newerPath, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF; DROP TABLE users;"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", MainSchemaVersion+1)); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	_ = os.Remove(mainPath)
	if _, _, err := OpenWithRecovery(mainPath, actPath, backupsDir); !errors.Is(err, ErrDatabaseNewer) {
		t.Fatalf("future schema backup with renamed users table = %v, want ErrDatabaseNewer", err)
	}
}

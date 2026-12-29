package main

import (
	"bytes"
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/db"
)

func TestBackupCLIVerifyAndRestoreOffline(t *testing.T) {
	ctx := context.Background()
	srcDir := t.TempDir()
	dbm, err := db.Open(filepath.Join(srcDir, "vibarr.db"), filepath.Join(srcDir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner1', 'hash', 'owner', '2026-01-01T00:00:00Z')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	pass := "offline-recovery-passphrase-2026"
	archivePath, _, _, err := backup.ExportToFile(ctx, dbm, t.TempDir(), "0.0.221", pass, backup.KDFParams{Time: 1, MemoryKiB: 8 * 1024, Threads: 1})
	if err != nil {
		t.Fatalf("ExportToFile: %v", err)
	}
	_ = dbm.Close()

	t.Setenv("VIBARR_BACKUP_PASSPHRASE", pass)

	var out, errBuf bytes.Buffer
	code := runBackupCLI([]string{"verify", "--file", archivePath}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), `"ok": true`) {
		t.Fatalf("backup verify exit=%d out=%s err=%s", code, out.String(), errBuf.String())
	}

	// Restore offline into a fresh target config directory.
	dstDir := t.TempDir()
	out.Reset()
	errBuf.Reset()
	code = runBackupCLI([]string{"restore", "--file", archivePath, "--config-dir", dstDir}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), `"restored": true`) {
		t.Fatalf("backup restore exit=%d out=%s err=%s", code, out.String(), errBuf.String())
	}

	restoredDB, err := db.Open(filepath.Join(dstDir, "vibarr.db"), filepath.Join(dstDir, "activity.db"))
	if err != nil {
		t.Fatalf("open restored DB: %v", err)
	}
	defer restoredDB.Close()
	var ownerCount int
	if err := restoredDB.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE username = 'owner1' AND role = 'owner'").Scan(&ownerCount); err != nil || ownerCount != 1 {
		t.Fatalf("restored owner count = %d (%v), want 1", ownerCount, err)
	}
}

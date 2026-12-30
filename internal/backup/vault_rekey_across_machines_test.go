package backup_test

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/db"
)

func TestBackupRestoreRekeysVaultAcrossMachines(t *testing.T) {
	ctx := context.Background()
	pass := "correct-horse-battery-staple-99"
	fastKDF := backup.KDFParams{Time: 1, MemoryKiB: 8 * 1024, Threads: 1, ChunkSize: 64 << 10}

	// Machine A: fresh DB with its own .vibarr.key and an encrypted indexer key + owner account.
	dirA := t.TempDir()
	dbA, err := db.Open(filepath.Join(dirA, "main.db"), filepath.Join(dirA, "cache.db"))
	if err != nil {
		t.Fatalf("open dbA: %v", err)
	}
	defer dbA.Close()

	secretKey := "NZBGEEK_CROSS_HOST_SECRET_42"
	encOnA := dbA.EncryptSecret("indexers.api_key", secretKey)
	if err := dbA.WriteMain(ctx, func(tx *sql.Tx) error {
		ts := "2026-01-01T00:00:00Z"
		if _, err := tx.ExecContext(ctx, `INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', ?)`, ts); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO indexers (name, protocol, base_url, api_key, enabled, created_at, updated_at) VALUES ('Geek', 'newznab', 'https://api.nzbgeek.info', ?, 1, ?, ?)`, encOnA, ts, ts)
		return err
	}); err != nil {
		t.Fatalf("seed dbA: %v", err)
	}

	tmpDir := t.TempDir()
	bakPath, exportManifest, _, err := backup.ExportToFile(ctx, dbA, tmpDir, "0.0.190", pass, fastKDF)
	if err != nil {
		t.Fatalf("ExportToFile: %v", err)
	}
	if exportManifest.VaultKey != "" {
		t.Fatal("ExportToFile must strip VaultKey from returned Manifest")
	}

	bakBytes, err := os.ReadFile(bakPath)
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if bytes.Contains(bakBytes, []byte(secretKey)) {
		t.Fatal("encrypted .vbrbak must not contain plaintext secret")
	}

	// VerifyArchive must also strip VaultKey before returning VerifyReport.
	vfyRep, err := backup.VerifyArchive(ctx, bytes.NewReader(bakBytes), tmpDir, pass)
	if err != nil {
		t.Fatalf("VerifyArchive: %v", err)
	}
	if vfyRep.Manifest.VaultKey != "" {
		t.Fatal("VerifyArchive must strip VaultKey from returned Manifest")
	}

	// Machine B: completely separate install with a DIFFERENT .vibarr.key!
	dirB := t.TempDir()
	dbB, err := db.Open(filepath.Join(dirB, "main.db"), filepath.Join(dirB, "cache.db"))
	if err != nil {
		t.Fatalf("open dbB: %v", err)
	}
	defer dbB.Close()

	if dbA.ExportVaultKeyForBackup() == dbB.ExportVaultKeyForBackup() {
		t.Fatal("expected distinct vault keys on Machine A and Machine B")
	}
	// Sanity check: Machine B cannot decrypt Machine A's ciphertext directly.
	if _, err := dbB.DecryptSecret("indexers.api_key", encOnA); err == nil {
		t.Fatal("Machine B should not be able to decrypt Machine A ciphertext directly")
	}

	backupsDirB := filepath.Join(dirB, "backups")
	res, err := backup.RestoreArchive(ctx, dbB, bytes.NewReader(bakBytes), backupsDirB, pass, nil, nil)
	if err != nil {
		t.Fatalf("RestoreArchive on Machine B: %v", err)
	}
	if res.Report.Manifest.VaultKey != "" {
		t.Fatal("RestoreArchive must strip VaultKey from returned Manifest")
	}

	// After restore, Machine B MUST have re-sealed the credential under Machine B's vault key!
	var storedOnB string
	if err := dbB.Main.QueryRowContext(ctx, `SELECT api_key FROM indexers WHERE name='Geek'`).Scan(&storedOnB); err != nil {
		t.Fatalf("query restored indexer on B: %v", err)
	}
	if !db.IsEncryptedSecret(storedOnB) {
		t.Fatalf("expected re-sealed v1: ciphertext on B, got %q", storedOnB)
	}
	if storedOnB == encOnA {
		t.Fatal("expected Machine B to re-encrypt ciphertext under Machine B's vault key")
	}
	got, err := dbB.DecryptSecret("indexers.api_key", storedOnB)
	if err != nil || got != secretKey {
		t.Fatalf("Machine B failed to decrypt restored credential: got %q, err=%v", got, err)
	}
}

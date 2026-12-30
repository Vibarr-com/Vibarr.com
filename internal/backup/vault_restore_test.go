package backup_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/db"
)

const (
	vaultTestPass   = "correct-horse-battery-staple-99"
	vaultTestSecret = "CROSS_HOST_INDEXER_SECRET_42"
)

var vaultTestKDF = backup.KDFParams{Time: 1, MemoryKiB: 8 * 1024, Threads: 1, ChunkSize: 64 << 10}

func openVaultHost(t *testing.T) (*db.Manager, string) {
	t.Helper()
	dir := t.TempDir()
	mgr, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr, dir
}

// seedOwnerAndIndexer adds an owner plus one indexer whose api_key column holds storedKey verbatim.
func seedOwnerAndIndexer(t *testing.T, mgr *db.Manager, owner, storedKey string) {
	t.Helper()
	ctx := context.Background()
	if err := mgr.WriteMain(ctx, func(tx *sql.Tx) error {
		ts := "2026-01-01T00:00:00Z"
		if _, err := tx.ExecContext(ctx, `INSERT INTO users (username, password_hash, role, created_at) VALUES (?, 'hash', 'owner', ?)`, owner, ts); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO indexers (name, protocol, base_url, api_key, created_at, updated_at) VALUES ('idx', 'newznab', 'https://idx.example.invalid', ?, ?, ?)`, storedKey, ts, ts)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

// archiveWithManifestKey packs a snapshot of src into a .vbrbak whose manifest carries vaultKey.
func archiveWithManifestKey(t *testing.T, src *db.Manager, vaultKey string) []byte {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	snapName, _, err := src.CreateVerifiedBackup(ctx, tmp, "export")
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	var buf bytes.Buffer
	manifest := backup.Manifest{AppVersion: "test", Source: "vibarr", VaultKey: vaultKey}
	if err := backup.EncryptSnapshot(&buf, filepath.Join(tmp, snapName), vaultTestPass, vaultTestKDF, manifest); err != nil {
		t.Fatalf("EncryptSnapshot: %v", err)
	}
	return buf.Bytes()
}

func TestRestoreRefusesBackupWhoseCredentialsNoKeyCanRead(t *testing.T) {
	ctx := context.Background()
	source, _ := openVaultHost(t)
	seedOwnerAndIndexer(t, source, "source-owner", source.EncryptSecret("indexers.api_key", vaultTestSecret))
	// The archive lost its key: the manifest names none, and the target has a different one.
	archive := archiveWithManifestKey(t, source, "")

	target, targetDir := openVaultHost(t)
	seedOwnerAndIndexer(t, target, "target-owner", target.EncryptSecret("indexers.api_key", "target-secret"))

	_, err := backup.RestoreArchive(ctx, target, bytes.NewReader(archive), filepath.Join(targetDir, "backups"), vaultTestPass, nil, nil)
	if err == nil {
		t.Fatal("restore succeeded although every credential in the backup is unreadable on this server")
	}
	if !errors.Is(err, db.ErrVaultKeyMismatch) || backup.ErrorCode(err) != "vault_key_mismatch" {
		t.Fatalf("expected a vault key mismatch refusal, got %v (%s)", err, backup.ErrorCode(err))
	}

	// The live database is exactly as it was.
	var owner, stored string
	if err := target.Main.QueryRowContext(ctx, "SELECT username FROM users").Scan(&owner); err != nil || owner != "target-owner" {
		t.Fatalf("live users changed by a refused restore: %q %v", owner, err)
	}
	if err := target.Main.QueryRowContext(ctx, "SELECT api_key FROM indexers").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if got := target.MustDecryptSecret("indexers.api_key", stored); got != "target-secret" {
		t.Fatalf("live secret changed by a refused restore: %q", got)
	}
}

func TestStagedSnapshotIsReadableWithLocalKeyBeforeLiveRestore(t *testing.T) {
	ctx := context.Background()
	source, _ := openVaultHost(t)
	seedOwnerAndIndexer(t, source, "source-owner", source.EncryptSecret("indexers.api_key", vaultTestSecret))
	tmp := t.TempDir()
	snapName, _, err := source.CreateVerifiedBackup(ctx, tmp, "export")
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	staged := filepath.Join(tmp, snapName)

	target, _ := openVaultHost(t)
	unreadable, err := target.RekeySnapshotSecrets(ctx, staged, source.ExportVaultKeyForBackup())
	if err != nil || unreadable != 0 {
		t.Fatalf("RekeySnapshotSecrets: unreadable=%d err=%v", unreadable, err)
	}

	// Whatever happens to the process from here on, the copy that goes live is already under the local key.
	conn, err := sql.Open("sqlite", db.SQLiteFileURI(staged, true))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var stored string
	if err := conn.QueryRowContext(ctx, "SELECT api_key FROM indexers").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if got, err := target.DecryptSecret("indexers.api_key", stored); err != nil || got != vaultTestSecret {
		t.Fatalf("staged secret not readable with the local key: %q %v", got, err)
	}
	if _, err := source.DecryptSecret("indexers.api_key", stored); err == nil {
		t.Fatal("staged secret is still sealed with the source key")
	}
}

func TestRestoreOfPreVaultBackupEncryptsSecretsAndLeavesNoPlaintext(t *testing.T) {
	ctx := context.Background()
	const plaintextKey = "PRE_VAULT_PLAINTEXT_INDEXER_KEY_77"
	source, _ := openVaultHost(t)
	seedOwnerAndIndexer(t, source, "source-owner", "placeholder")
	// Put the key back in plaintext, as a build without the vault stored it.
	if _, err := source.Main.ExecContext(ctx, "UPDATE indexers SET api_key = ?", plaintextKey); err != nil {
		t.Fatal(err)
	}
	archive := archiveWithManifestKey(t, source, "")

	target, targetDir := openVaultHost(t)
	res, err := backup.RestoreArchive(ctx, target, bytes.NewReader(archive), filepath.Join(targetDir, "backups"), vaultTestPass, nil, nil)
	if err != nil || !res.Restored {
		t.Fatalf("restore of pre-vault backup: %v", err)
	}
	var stored string
	if err := target.Main.QueryRowContext(ctx, "SELECT api_key FROM indexers").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !db.IsEncryptedSecret(stored) {
		t.Fatalf("pre-vault secret was restored unencrypted: %q", stored)
	}
	if got := target.MustDecryptSecret("indexers.api_key", stored); got != plaintextKey {
		t.Fatalf("restored secret unreadable: %q", got)
	}
	for _, name := range []string{"vibarr.db", "vibarr.db-wal"} {
		raw, err := os.ReadFile(filepath.Join(targetDir, name))
		if err != nil {
			continue
		}
		if bytes.Contains(raw, []byte(plaintextKey)) {
			t.Fatalf("%s holds the plaintext secret after restore", name)
		}
	}
}

func TestRestoreKeepsReadableCredentialsWhenSomeAreOrphaned(t *testing.T) {
	ctx := context.Background()
	stranger, _ := openVaultHost(t)
	source, _ := openVaultHost(t)
	seedOwnerAndIndexer(t, source, "source-owner", source.EncryptSecret("indexers.api_key", vaultTestSecret))
	orphan := stranger.EncryptSecret("download_clients.secret", "sealed-with-a-key-nobody-has")
	if _, err := source.Main.ExecContext(ctx, `INSERT INTO download_clients (name, kind, base_url, secret, created_at, updated_at) VALUES ('c', 'sabnzbd', 'http://127.0.0.1:1', ?, 't', 't')`, orphan); err != nil {
		t.Fatal(err)
	}
	archive := archiveWithManifestKey(t, source, source.ExportVaultKeyForBackup())

	target, targetDir := openVaultHost(t)
	res, err := backup.RestoreArchive(ctx, target, bytes.NewReader(archive), filepath.Join(targetDir, "backups"), vaultTestPass, nil, nil)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(res.Report.Warnings) == 0 {
		t.Fatal("expected a warning about the credential that could not be decrypted")
	}
	var storedKey, storedSecret string
	if err := target.Main.QueryRowContext(ctx, "SELECT api_key FROM indexers").Scan(&storedKey); err != nil {
		t.Fatal(err)
	}
	if got := target.MustDecryptSecret("indexers.api_key", storedKey); got != vaultTestSecret {
		t.Fatalf("readable credential lost in restore: %q", got)
	}
	if err := target.Main.QueryRowContext(ctx, "SELECT secret FROM download_clients").Scan(&storedSecret); err != nil {
		t.Fatal(err)
	}
	if storedSecret != orphan {
		t.Fatal("the unreadable credential must be carried over untouched")
	}
}

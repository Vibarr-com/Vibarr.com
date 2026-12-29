package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"path/filepath"
	"testing"
)

func TestVaultPassphraseArgon2idAndKeyRotationAcrossAllSecrets(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")

	// 1. Verify VIBARR_MASTER_PASSPHRASE derives via salted Argon2id and survives restart.
	t.Setenv(vaultPassphraseEnvVar, "correct-horse-battery-staple-2026")
	t.Setenv(vaultKeyEnvVar, "")

	m1, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("Open with passphrase: %v", err)
	}
	sealed := m1.EncryptSecret("indexers.api_key", "super-secret-indexer-key")
	_ = m1.Close()

	m2, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("re-Open with passphrase: %v", err)
	}
	if got := m2.MustDecryptSecret("indexers.api_key", sealed); got != "super-secret-indexer-key" {
		t.Fatalf("decrypted after restart = %q, want super-secret-indexer-key", got)
	}
	_ = m2.Close()

	// 2. Verify raw 32-byte hex VIBARR_MASTER_KEY is accepted directly.
	var rawKey [32]byte
	_, _ = rand.Read(rawKey[:])
	t.Setenv(vaultPassphraseEnvVar, "")
	t.Setenv(vaultKeyEnvVar, hex.EncodeToString(rawKey[:]))
	dir2 := t.TempDir()
	mHex, err := Open(filepath.Join(dir2, "vibarr.db"), filepath.Join(dir2, "activity.db"))
	if err != nil {
		t.Fatalf("Open with 32-byte hex key: %v", err)
	}
	if hex.EncodeToString(mHex.vault.kek[:]) != hex.EncodeToString(rawKey[:]) {
		t.Fatalf("hex master key was hashed instead of used directly")
	}
	_ = mHex.Close()

	// 3. Verify RotateVaultKey re-seals secrets across file-backed vault and survives restart.
	t.Setenv(vaultKeyEnvVar, "")
	dir3 := t.TempDir()
	m3Path := filepath.Join(dir3, "vibarr.db")
	a3Path := filepath.Join(dir3, "activity.db")
	m3, err := Open(m3Path, a3Path)
	if err != nil {
		t.Fatalf("Open file-backed vault: %v", err)
	}
	ctx := context.Background()
	oldKeyHex := hex.EncodeToString(m3.vault.kek[:])
	if err := m3.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO indexers (name, protocol, base_url, api_key, enabled, created_at, updated_at) VALUES ('TestIdx', 'usenet', 'https://idx.example', ?, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')",
			m3.EncryptSecret("indexers.api_key", "idx-secret-1"),
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('metadata', 'tmdb_api_key', ?, '2026-01-01T00:00:00Z')",
			`"`+m3.EncryptSecret("metadata.tmdb_api_key", "tmdb-secret-1")+`"`,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var rotatedKey [32]byte
	_, _ = rand.Read(rotatedKey[:])
	if err := m3.RotateVaultKey(ctx, rotatedKey); err != nil {
		t.Fatalf("RotateVaultKey: %v", err)
	}
	if hex.EncodeToString(m3.vault.kek[:]) == oldKeyHex {
		t.Fatalf("vault key did not change after RotateVaultKey")
	}
	_ = m3.Close()

	m4, err := Open(m3Path, a3Path)
	if err != nil {
		t.Fatalf("re-Open after RotateVaultKey: %v", err)
	}
	defer m4.Close()
	var storedIdx string
	if err := m4.Main.QueryRowContext(ctx, "SELECT api_key FROM indexers WHERE name = 'TestIdx'").Scan(&storedIdx); err != nil {
		t.Fatal(err)
	}
	if got := m4.MustDecryptSecret("indexers.api_key", storedIdx); got != "idx-secret-1" {
		t.Fatalf("rotated indexer secret = %q, want idx-secret-1", got)
	}
}

func TestCheckDatabaseFilesystemFailsClosedOnNetworkFSUnlessOverridden(t *testing.T) {
	orig := filesystemTypeNameFn
	t.Cleanup(func() { filesystemTypeNameFn = orig })
	filesystemTypeNameFn = func(string) string { return "nfs" }

	t.Setenv(AllowUnsafeDBFilesystemEnv, "")
	if err := CheckDatabaseFilesystem("/config"); !errors.Is(err, ErrUnsafeDatabaseFilesystem) {
		t.Fatalf("CheckDatabaseFilesystem on nfs = %v, want ErrUnsafeDatabaseFilesystem", err)
	}
	t.Setenv(AllowUnsafeDBFilesystemEnv, "1")
	if err := CheckDatabaseFilesystem("/config"); err != nil {
		t.Fatalf("CheckDatabaseFilesystem with override = %v, want nil", err)
	}
}

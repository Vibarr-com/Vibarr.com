package db

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testTOTPSecret = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"

// openVaultTestDB opens (or reopens) the databases in dir.
func openVaultTestDB(t *testing.T, dir string) (*Manager, error) {
	t.Helper()
	return Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
}

// seedVaultSecrets stores one indexer key and a 2FA-enabled owner through the vault and closes the database.
func seedVaultSecrets(t *testing.T, dir string) {
	t.Helper()
	mgr, err := openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ctx := context.Background()
	err = mgr.WriteMain(ctx, func(tx *sql.Tx) error {
		ts := "2026-01-01T00:00:00Z"
		if _, err := tx.ExecContext(ctx, `INSERT INTO indexers (name, protocol, base_url, api_key, created_at, updated_at) VALUES ('idx', 'newznab', 'https://idx.example.invalid', ?, ?, ?)`,
			mgr.EncryptSecret("indexers.api_key", "indexer-key-1234567890"), ts, ts); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO users (username, password_hash, role, totp_secret, totp_enabled, created_at) VALUES ('owner', 'hash', 'owner', ?, 1, ?)`,
			mgr.EncryptSecret("users.totp_secret", testTOTPSecret), ts)
		return err
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func storedIndexerKey(t *testing.T, dir string) string {
	t.Helper()
	conn, err := sql.Open("sqlite", SQLiteFileURI(filepath.Join(dir, "vibarr.db"), true))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var stored string
	if err := conn.QueryRow("SELECT api_key FROM indexers WHERE name = 'idx'").Scan(&stored); err != nil {
		t.Fatalf("read stored key: %v", err)
	}
	return stored
}

func TestMissingKeyFileStopsStartupInsteadOfGeneratingNewKey(t *testing.T) {
	dir := t.TempDir()
	seedVaultSecrets(t, dir)
	keyPath := filepath.Join(dir, vaultKeyFilename)
	original, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read key: %v", err)
	}
	storedBefore := storedIndexerKey(t, dir)
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}

	mgr, err := openVaultTestDB(t, dir)
	if err == nil {
		_ = mgr.Close()
		t.Fatal("Open succeeded without the key file: a new key would orphan every saved credential")
	}
	if !errors.Is(err, ErrVaultKeyMismatch) {
		t.Fatalf("expected ErrVaultKeyMismatch, got %v", err)
	}
	if !strings.Contains(err.Error(), keyPath) || !strings.Contains(err.Error(), vaultAcceptKeyLossEnvVar) {
		t.Fatalf("error must name the key file and the way out, got: %v", err)
	}
	if _, statErr := os.Stat(keyPath); !os.IsNotExist(statErr) {
		t.Fatal("a refused start must not leave a new key file behind")
	}
	if got := storedIndexerKey(t, dir); got != storedBefore {
		t.Fatal("a refused start must not change stored ciphertext")
	}

	// Putting the original key back makes everything readable again.
	if err := os.WriteFile(keyPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr, err = openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open with restored key: %v", err)
	}
	defer mgr.Close()
	if got := mgr.MustDecryptSecret("indexers.api_key", storedBefore); got != "indexer-key-1234567890" {
		t.Fatalf("secret unreadable after key restore: %q", got)
	}
}

func TestDamagedOrForeignKeyStopsStartup(t *testing.T) {
	cases := map[string]func(original string) string{
		"truncated": func(o string) string { return o[:40] },
		"one character changed": func(o string) string {
			if o[0] == '0' {
				return "1" + o[1:]
			}
			return "0" + o[1:]
		},
		"unrelated text": func(string) string { return "this is not the key that sealed the data\n" },
		"empty":          func(string) string { return "" },
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			seedVaultSecrets(t, dir)
			keyPath := filepath.Join(dir, vaultKeyFilename)
			original, err := os.ReadFile(keyPath)
			if err != nil {
				t.Fatal(err)
			}
			storedBefore := storedIndexerKey(t, dir)
			damaged := damage(string(original))
			if err := os.WriteFile(keyPath, []byte(damaged), 0o600); err != nil {
				t.Fatal(err)
			}
			mgr, err := openVaultTestDB(t, dir)
			if err == nil {
				_ = mgr.Close()
				t.Fatal("Open succeeded with a key that cannot read the saved credentials")
			}
			if after, _ := os.ReadFile(keyPath); string(after) != damaged {
				t.Fatal("a refused start must not rewrite the key file")
			}
			if got := storedIndexerKey(t, dir); got != storedBefore {
				t.Fatal("a refused start must not change stored ciphertext")
			}
		})
	}
}

func TestSwitchingBetweenKeyFileAndEnvKeyStopsStartup(t *testing.T) {
	dir := t.TempDir()
	seedVaultSecrets(t, dir)

	t.Setenv(vaultKeyEnvVar, "an-operator-supplied-master-secret")
	mgr, err := openVaultTestDB(t, dir)
	if err == nil {
		_ = mgr.Close()
		t.Fatal("Open succeeded with an env key that never sealed this database")
	}
	if !errors.Is(err, ErrVaultKeyMismatch) || !strings.Contains(err.Error(), vaultKeyEnvVar) {
		t.Fatalf("expected a mismatch error naming %s, got %v", vaultKeyEnvVar, err)
	}

	envDir := t.TempDir()
	seedVaultSecrets(t, envDir)
	t.Setenv(vaultKeyEnvVar, "")
	mgr, err = openVaultTestDB(t, envDir)
	if err == nil {
		_ = mgr.Close()
		t.Fatal("Open succeeded after the env key was removed")
	}
	if _, statErr := os.Stat(filepath.Join(envDir, vaultKeyFilename)); !os.IsNotExist(statErr) {
		t.Fatal("a refused start must not create a key file")
	}
}

func TestAcceptedKeyLossKeepsCiphertextAndSwitchesOffUnreadableTwoFactor(t *testing.T) {
	dir := t.TempDir()
	seedVaultSecrets(t, dir)
	storedBefore := storedIndexerKey(t, dir)
	if err := os.Remove(filepath.Join(dir, vaultKeyFilename)); err != nil {
		t.Fatal(err)
	}

	t.Setenv(vaultAcceptKeyLossEnvVar, "1")
	mgr, err := openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open with accepted key loss: %v", err)
	}
	var totpEnabled int
	if err := mgr.Main.QueryRow("SELECT totp_enabled FROM users WHERE username = 'owner'").Scan(&totpEnabled); err != nil {
		t.Fatal(err)
	}
	if totpEnabled != 0 {
		t.Fatal("2FA must be switched off when its secret is unreadable, or the owner is locked out")
	}
	if got := mgr.MustDecryptSecret("indexers.api_key", storedBefore); got != "" {
		t.Fatalf("unreadable secret must read as empty, got %q", got)
	}
	fresh := mgr.EncryptSecret("indexers.api_key", "re-entered-key")
	if got := mgr.MustDecryptSecret("indexers.api_key", fresh); got != "re-entered-key" {
		t.Fatalf("new secrets must work after accepting the loss, got %q", got)
	}
	if err := mgr.Close(); err != nil {
		t.Fatal(err)
	}
	if got := storedIndexerKey(t, dir); got != storedBefore {
		t.Fatal("accepting the loss must leave the old ciphertext in place")
	}

	// Later starts work without the variable even though old credentials are still unreadable.
	t.Setenv(vaultAcceptKeyLossEnvVar, "")
	mgr, err = openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open after accepted key loss: %v", err)
	}
	_ = mgr.Close()
}

func TestTwoFactorSecretReadableWithRightKeyStaysEnabled(t *testing.T) {
	dir := t.TempDir()
	seedVaultSecrets(t, dir)
	t.Setenv(vaultAcceptKeyLossEnvVar, "1")
	mgr, err := openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer mgr.Close()
	var totpEnabled int
	var stored string
	if err := mgr.Main.QueryRow("SELECT totp_enabled, totp_secret FROM users WHERE username = 'owner'").Scan(&totpEnabled, &stored); err != nil {
		t.Fatal(err)
	}
	if totpEnabled != 1 || mgr.MustDecryptSecret("users.totp_secret", stored) != testTOTPSecret {
		t.Fatal("the accept-loss switch must not touch 2FA when the key is right")
	}
}

func TestKeyFileIsNeverReplacedOnceCreated(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, vaultKeyFilename)
	created, err := createKeyFileExclusive(keyPath, []byte("first\n"))
	if err != nil || !created {
		t.Fatalf("first create: created=%v err=%v", created, err)
	}
	created, err = createKeyFileExclusive(keyPath, []byte("second\n"))
	if err != nil || created {
		t.Fatalf("second create must report the existing file: created=%v err=%v", created, err)
	}
	if got, _ := os.ReadFile(keyPath); string(got) != "first\n" {
		t.Fatalf("existing key file was replaced: %q", got)
	}
	leftovers, _ := filepath.Glob(filepath.Join(dir, vaultKeyFilename+".*"))
	if len(leftovers) != 0 {
		t.Fatalf("temp key files left behind: %v", leftovers)
	}
}

// Two processes can start on a new config folder at the same moment, each with its own freshly
// generated key in memory. The one that finds the key file already written must switch to it.
func TestStarterThatFindsKeyFileAlreadyWrittenAdoptsThatKey(t *testing.T) {
	dir := t.TempDir()
	first, err := openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer first.Close()
	keyPath := filepath.Join(dir, vaultKeyFilename)
	onDisk, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}

	var lateKey [32]byte
	lateKey[0] = 1
	late, err := newSecretVaultFromKey(lateKey)
	if err != nil {
		t.Fatal(err)
	}
	late.keyPath, late.unsaved = keyPath, true
	second := &Manager{Main: first.Main, mainPath: first.mainPath, vault: late}
	if err := second.bindVaultKey(context.Background()); err != nil {
		t.Fatalf("bindVaultKey for the late starter: %v", err)
	}

	if after, _ := os.ReadFile(keyPath); string(after) != string(onDisk) {
		t.Fatal("the late starter replaced the key file")
	}
	sealed := first.EncryptSecret("indexers.api_key", "shared-secret")
	if got, err := second.DecryptSecret("indexers.api_key", sealed); err != nil || got != "shared-secret" {
		t.Fatalf("the late starter kept its own key: %v", err)
	}
	if got, err := first.DecryptSecret("indexers.api_key", second.EncryptSecret("indexers.api_key", "other")); err != nil || got != "other" {
		t.Fatalf("the first starter cannot read what the late starter sealed: %v", err)
	}
}

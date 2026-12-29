package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var upgradeTestSecrets = map[string]string{
	"indexers.api_key":      "indexer-key-from-an-older-release",
	"users.totp_secret":     testTOTPSecret,
	"metadata.tmdb_api_key": "tmdb-key-from-an-older-release",
}

// writeOlderReleaseDatabase lays out dir the way releases before the wrapped data key did: every
// credential (and optionally the key check) sealed directly with key, no wrapped data key and no
// key file. It returns the stored ciphertext of each secret.
func writeOlderReleaseDatabase(t *testing.T, dir string, key [32]byte, withKeyCheck bool) map[string]string {
	t.Helper()
	t.Setenv(vaultKeyEnvVar, "")
	t.Setenv(vaultPassphraseEnvVar, "")
	mgr, err := openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	old, err := newSecretVaultFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	stored := map[string]string{}
	for aad, plain := range upgradeTestSecrets {
		stored[aad] = old.Encrypt(aad, plain)
	}
	ctx := context.Background()
	err = mgr.WriteMain(ctx, func(tx *sql.Tx) error {
		ts := "2026-01-01T00:00:00Z"
		if _, err := tx.ExecContext(ctx, `INSERT INTO indexers (name, protocol, base_url, api_key, created_at, updated_at) VALUES ('idx', 'newznab', 'https://idx.example.invalid', ?, ?, ?)`,
			stored["indexers.api_key"], ts, ts); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO users (username, password_hash, role, totp_secret, totp_enabled, created_at) VALUES ('owner', 'hash', 'owner', ?, 1, ?)`,
			stored["users.totp_secret"], ts); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('metadata', 'tmdb_api_key', ?, ?)`,
			`"`+stored["metadata.tmdb_api_key"]+`"`, ts); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM schema_meta WHERE key IN (?, ?, ?)`,
			vaultWrappedDEKMetaKey, vaultActiveKeyIDMetaKey, vaultKeyCheckMetaKey); err != nil {
			return err
		}
		if withKeyCheck {
			_, err := tx.ExecContext(ctx, upsertSchemaMeta, vaultKeyCheckMetaKey, old.Encrypt(vaultKeyCheckAAD, vaultKeyCheckPlain))
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed older release layout: %v", err)
	}
	if err := mgr.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, vaultKeyFilename)); err != nil {
		t.Fatal(err)
	}
	return stored
}

// readStoredSecrets returns the stored ciphertext of every upgrade test secret.
func readStoredSecrets(t *testing.T, mgr *Manager) map[string]string {
	t.Helper()
	got := map[string]string{}
	var v string
	if err := mgr.Main.QueryRow("SELECT api_key FROM indexers WHERE name = 'idx'").Scan(&v); err != nil {
		t.Fatal(err)
	}
	got["indexers.api_key"] = v
	if err := mgr.Main.QueryRow("SELECT totp_secret FROM users WHERE username = 'owner'").Scan(&v); err != nil {
		t.Fatal(err)
	}
	got["users.totp_secret"] = v
	if err := mgr.Main.QueryRow("SELECT value_json FROM settings WHERE namespace = 'metadata' AND key = 'tmdb_api_key'").Scan(&v); err != nil {
		t.Fatal(err)
	}
	got["metadata.tmdb_api_key"] = strings.Trim(v, `"`)
	return got
}

func assertSecretsReadable(t *testing.T, mgr *Manager) {
	t.Helper()
	for aad, stored := range readStoredSecrets(t, mgr) {
		plain, err := mgr.DecryptSecret(aad, stored)
		if err != nil || plain != upgradeTestSecrets[aad] {
			t.Fatalf("%s unreadable: %q, %v", aad, plain, err)
		}
	}
	var totpEnabled int
	if err := mgr.Main.QueryRow("SELECT totp_enabled FROM users WHERE username = 'owner'").Scan(&totpEnabled); err != nil || totpEnabled != 1 {
		t.Fatalf("two-factor sign-in must stay on: enabled=%d err=%v", totpEnabled, err)
	}
}

func readMeta(t *testing.T, mgr *Manager, key string) string {
	t.Helper()
	v, err := readSchemaMeta(context.Background(), mgr.Main, key)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMasterKeyFromOlderReleaseStillOpensDatabase(t *testing.T) {
	encodings := map[string]func([]byte) string{
		"hex":       hex.EncodeToString,
		"base64":    base64.StdEncoding.EncodeToString,
		"base64url": base64.RawURLEncoding.EncodeToString,
	}
	for name, encode := range encodings {
		for _, withKeyCheck := range []bool{true, false} {
			label := name + "/with key check"
			if !withKeyCheck {
				label = name + "/credentials only"
			}
			t.Run(label, func(t *testing.T) {
				var raw [32]byte
				if _, err := rand.Read(raw[:]); err != nil {
					t.Fatal(err)
				}
				envValue := encode(raw[:])
				olderKey := sha256.Sum256([]byte("vibarr-credential-vault-v1:" + envValue))

				dir := t.TempDir()
				storedBefore := writeOlderReleaseDatabase(t, dir, olderKey, withKeyCheck)

				t.Setenv(vaultKeyEnvVar, envValue)
				mgr, err := openVaultTestDB(t, dir)
				if err != nil {
					t.Fatalf("upgrade with the same %s VIBARR_MASTER_KEY failed: %v", name, err)
				}
				assertSecretsReadable(t, mgr)
				for aad, stored := range readStoredSecrets(t, mgr) {
					if stored != storedBefore[aad] {
						t.Fatalf("%s was rewritten during the upgrade", aad)
					}
				}
				if mgr.vault.kek != raw {
					t.Fatal("the master key must now be used exactly as given")
				}
				if mgr.vault.dek != olderKey {
					t.Fatal("credentials sealed by the older release must keep their key")
				}
				record := readMeta(t, mgr, vaultWrappedDEKMetaKey)
				if !strings.HasPrefix(record, vaultWrapPrefix+vaultKeyID(raw)+":") {
					t.Fatalf("data key must be wrapped under the key as given, got %q", record)
				}
				if got := readMeta(t, mgr, vaultActiveKeyIDMetaKey); got != vaultKeyID(olderKey) {
					t.Fatalf("active key id = %q, want %q", got, vaultKeyID(olderKey))
				}
				if err := mgr.Close(); err != nil {
					t.Fatal(err)
				}

				// Later starts open the wrapped data key directly and change nothing.
				mgr, err = openVaultTestDB(t, dir)
				if err != nil {
					t.Fatalf("second start after upgrade: %v", err)
				}
				defer mgr.Close()
				assertSecretsReadable(t, mgr)
				if got := readMeta(t, mgr, vaultWrappedDEKMetaKey); got != record {
					t.Fatal("a normal start must not rewrite the wrapped data key")
				}

				// The stored ciphertext is untouched, so the older release could still read it.
				older, err := newSecretVaultFromKey(olderKey)
				if err != nil {
					t.Fatal(err)
				}
				for aad, stored := range readStoredSecrets(t, mgr) {
					if plain, err := older.Decrypt(aad, stored); err != nil || plain != upgradeTestSecrets[aad] {
						t.Fatalf("%s no longer opens with the older key: %v", aad, err)
					}
				}
			})
		}
	}
}

func TestRawMasterKeyStillRefusesForeignDatabase(t *testing.T) {
	var sealedWith, other [32]byte
	if _, err := rand.Read(sealedWith[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(other[:]); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	olderKey := sha256.Sum256([]byte("vibarr-credential-vault-v1:" + hex.EncodeToString(sealedWith[:])))
	storedBefore := writeOlderReleaseDatabase(t, dir, olderKey, true)

	t.Setenv(vaultKeyEnvVar, hex.EncodeToString(other[:]))
	mgr, err := openVaultTestDB(t, dir)
	if err == nil {
		_ = mgr.Close()
		t.Fatal("Open succeeded with a master key that never sealed this database")
	}
	if !errors.Is(err, ErrVaultKeyMismatch) {
		t.Fatalf("expected ErrVaultKeyMismatch, got %v", err)
	}
	if got := storedIndexerKey(t, dir); got != storedBefore["indexers.api_key"] {
		t.Fatal("a refused start must not change stored ciphertext")
	}
}

func TestFreshDatabaseUsesRawMasterKeyAsGiven(t *testing.T) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	t.Setenv(vaultPassphraseEnvVar, "")
	t.Setenv(vaultKeyEnvVar, base64.StdEncoding.EncodeToString(raw[:]))
	dir := t.TempDir()
	mgr, err := openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer mgr.Close()
	if mgr.vault.kek != raw {
		t.Fatal("a fresh database must use the decoded key, not the older derivation")
	}
	if !strings.HasPrefix(readMeta(t, mgr, vaultWrappedDEKMetaKey), vaultWrapPrefix+vaultKeyID(raw)+":") {
		t.Fatal("data key must be wrapped under the decoded key")
	}
}

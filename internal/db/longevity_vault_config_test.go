package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestVaultFutureVersionEnvelopeNeverCorruptedOrLeakedAsPlaintext(t *testing.T) {
	dir := t.TempDir()
	dbm, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer dbm.Close()

	// Simulated future cipher envelope (v2:) with 48 base64url bytes of payload.
	future := "v2:" + strings.Repeat("AbCdEf012345_-", 4)

	if !IsEncryptedSecret(future) {
		t.Errorf("IsEncryptedSecret(%q) = false, want true for future versioned envelope", future)
	}
	if got := dbm.EncryptSecret("indexers.api_key", future); got != future {
		t.Errorf("EncryptSecret double-encrypted future envelope: got %q, want unchanged %q", got, future)
	}
	if plain, err := dbm.DecryptSecret("indexers.api_key", future); !errors.Is(err, ErrUnsupportedVaultVersion) {
		t.Errorf("DecryptSecret(%q) = (%q, %v), want ErrUnsupportedVaultVersion", future, plain, err)
	}
	if got := dbm.MustDecryptSecret("indexers.api_key", future); got != "" {
		t.Errorf("MustDecryptSecret leaked future ciphertext %q, want empty string", got)
	}

	// Ensure migrateSecretsAtRest leaves future-versioned rows untouched instead of re-encrypting them.
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO indexers (name, protocol, base_url, api_key, enabled, created_at, updated_at) VALUES ('future-idx', 'newznab', 'https://idx.example', ?, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')", future)
		return err
	}); err != nil {
		t.Fatalf("insert future indexer: %v", err)
	}
	if err := dbm.migrateSecretsAtRest(ctx); err != nil {
		t.Fatalf("migrateSecretsAtRest: %v", err)
	}
	var stored string
	if err := dbm.Main.QueryRow("SELECT api_key FROM indexers WHERE name = 'future-idx'").Scan(&stored); err != nil {
		t.Fatalf("read api_key: %v", err)
	}
	if stored != future {
		t.Fatalf("migrateSecretsAtRest corrupted future v2 secret: got %q, want %q", stored, future)
	}
}

func TestVaultKeyCheckRefusesFutureVaultVersionWithoutOverwriting(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")

	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("initial Open: %v", err)
	}
	futureCheck := "v2:" + strings.Repeat("ZyXwVu987654_-", 4)
	if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(upsertSchemaMeta, vaultKeyCheckMetaKey, futureCheck)
		return err
	}); err != nil {
		_ = dbm.Close()
		t.Fatalf("write future vault_key_check: %v", err)
	}
	_ = dbm.Close()

	// Reopening with a build that only supports v1 must fail with ErrUnsupportedVaultVersion without overwriting vault_key_check.
	if reopened, err := Open(mainPath, actPath); !errors.Is(err, ErrUnsupportedVaultVersion) {
		if reopened != nil {
			_ = reopened.Close()
		}
		t.Fatalf("Open with v2 vault_key_check = %v, want ErrUnsupportedVaultVersion", err)
	}

	raw, err := sql.Open("sqlite", SQLiteFileURI(mainPath, true))
	if err != nil {
		t.Fatalf("reopen raw db: %v", err)
	}
	defer raw.Close()
	var kept string
	if err := raw.QueryRow("SELECT value FROM schema_meta WHERE key = ?", vaultKeyCheckMetaKey).Scan(&kept); err != nil {
		t.Fatalf("read vault_key_check: %v", err)
	}
	if kept != futureCheck {
		t.Fatalf("vault_key_check was overwritten: got %q, want %q", kept, futureCheck)
	}
}

func TestVaultShortUserSecretStartingWithVersionPrefixRemainsUsable(t *testing.T) {
	dir := t.TempDir()
	dbm, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer dbm.Close()

	for _, secret := range []string{"v2:my-short-pass", "v1:short", "v2:has spaces and ! punctuation " + strings.Repeat("x", 40)} {
		if IsEncryptedSecret(secret) {
			t.Errorf("user secret %q was misclassified as vault ciphertext", secret)
		}
		enc := dbm.EncryptSecret("download_clients.secret", secret)
		if !strings.HasPrefix(enc, "v1:") {
			t.Errorf("EncryptSecret(%q) = %q, want v1: ciphertext", secret, enc)
		}
		got, err := dbm.DecryptSecret("download_clients.secret", enc)
		if err != nil || got != secret {
			t.Errorf("round-trip %q -> %q (%v)", secret, got, err)
		}
	}
}

func TestUnknownLegacyAndFutureSettingsPreservedAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")

	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'legacy_flag_2025', 'true', '2025-01-01T00:00:00Z')"); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'future_feature_2035', '{\"nested\":42}', '2035-01-01T00:00:00Z')"); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('hosting', 'config', '{\"base_url\":\"\",\"future_proxy_opt\":true}', '2035-01-01T00:00:00Z')"); err != nil {
			return err
		}
		return nil
	}); err != nil {
		_ = dbm.Close()
		t.Fatalf("seed unknown settings: %v", err)
	}
	_ = dbm.Close()

	reopened, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("reopen with unknown legacy/future settings: %v", err)
	}
	defer reopened.Close()

	for k, want := range map[string]string{
		"legacy_flag_2025":    "true",
		"future_feature_2035": `{"nested":42}`,
	} {
		var got string
		if err := reopened.Main.QueryRow("SELECT value_json FROM settings WHERE namespace = 'general' AND key = ?", k).Scan(&got); err != nil {
			t.Fatalf("missing setting %q after reopen: %v", k, err)
		}
		if got != want {
			t.Fatalf("setting %q = %q, want %q", k, got, want)
		}
	}
}

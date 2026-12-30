package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSecretVaultRoundTripTamperAndAAD(t *testing.T) {
	dir := t.TempDir()
	mgr, err := Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "cache.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer mgr.Close()

	// Key file must exist with 0600 permissions on Unix.
	keyPath := mgr.VaultKeyPath()
	if keyPath == "" {
		t.Fatal("expected on-disk VaultKeyPath")
	}
	fi, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat key file: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected key file mode 0600, got %o", fi.Mode().Perm())
	}

	// Empty stays empty.
	if got := mgr.EncryptSecret("indexers.api_key", ""); got != "" {
		t.Fatalf("expected empty string, got %q", got)
	}

	plain := "super-secret-indexer-key-987654"
	ct1 := mgr.EncryptSecret("indexers.api_key", plain)
	ct2 := mgr.EncryptSecret("indexers.api_key", plain)
	if !IsEncryptedSecret(ct1) || !IsEncryptedSecret(ct2) {
		t.Fatalf("expected v1: prefix on ciphertexts, got %q / %q", ct1, ct2)
	}
	if ct1 == ct2 {
		t.Fatal("expected distinct random nonces per encryption")
	}
	if strings.Contains(ct1, plain) {
		t.Fatal("ciphertext must not contain plaintext")
	}
	// Already-encrypted values are returned unchanged (idempotent).
	if again := mgr.EncryptSecret("indexers.api_key", ct1); again != ct1 {
		t.Fatal("expected EncryptSecret to be idempotent on v1: inputs")
	}

	dec, err := mgr.DecryptSecret("indexers.api_key", ct1)
	if err != nil || dec != plain {
		t.Fatalf("DecryptSecret failed: got %q, err=%v", dec, err)
	}

	// Cross-column AAD swap MUST fail authentication.
	if _, err := mgr.DecryptSecret("download_clients.secret", ct1); err == nil {
		t.Fatal("expected cross-column AAD swap to fail decryption")
	}
	if got := mgr.MustDecryptSecret("download_clients.secret", ct1); got != "" {
		t.Fatalf("expected MustDecryptSecret to return empty on AAD mismatch, got %q", got)
	}

	// 1-byte ciphertext tamper MUST fail authentication.
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(ct1, vaultPrefix))
	if err != nil {
		t.Fatalf("decode ciphertext: %v", err)
	}
	raw[len(raw)-1] ^= 0x01
	tampered := vaultPrefix + base64.RawURLEncoding.EncodeToString(raw)
	if _, err := mgr.DecryptSecret("indexers.api_key", tampered); err == nil {
		t.Fatal("expected 1-byte tamper to fail GCM authentication")
	}
	if got := mgr.MustDecryptSecret("indexers.api_key", tampered); got != "" {
		t.Fatalf("expected MustDecryptSecret to return empty on tampered ciphertext, got %q", got)
	}
}

func TestSecretVaultMigratesLegacyPlaintextAndZeroPlaintextOnDisk(t *testing.T) {
	dir := t.TempDir()
	mgr, err := Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "cache.db"))
	if err != nil {
		t.Fatalf("Open 1: %v", err)
	}

	ctx := context.Background()
	secrets := map[string]string{
		"indexer":  "PLAIN_INDEXER_KEY_XYZ123",
		"client":   "PLAIN_DOWNLOAD_SECRET_ABC456",
		"extapp":   "PLAIN_RADARR_KEY_DEF789",
		"totp":     "JBSWY3DPEHPK3PXP_TEST_TOTP",
		"webhook":  "https://discord.com/api/webhooks/12345/PLAIN_WEBHOOK_TOK",
		"playlist": "https://tv.example.invalid/iptv/user1/PLAIN_IPTV_PASS/Default",
		"tmdb":     "PLAIN_TMDB_API_KEY_555",
		"smtp":     "PLAIN_SMTP_PASSWORD_777",
		"vpn":      "PLAIN_GLUETUN_KEY_999",
	}

	// Simulate a legacy pre-v0.0.190 database with plaintext credentials written directly via SQL.
	err = mgr.WriteMain(ctx, func(tx *sql.Tx) error {
		ts := "2026-01-01T00:00:00Z"
		if _, err := tx.ExecContext(ctx, `INSERT INTO indexers (name, protocol, base_url, api_key, enabled, created_at, updated_at) VALUES ('LegacyIdx', 'newznab', 'https://idx.example', ?, 1, ?, ?)`, secrets["indexer"], ts, ts); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO download_clients (name, kind, base_url, secret, enabled, created_at, updated_at) VALUES ('LegacyClient', 'sabnzbd', 'http://127.0.0.1:8080', ?, 1, ?, ?)`, secrets["client"], ts, ts); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO external_apps (name, app_type, base_url, api_key, enabled, created_at, updated_at) VALUES ('LegacyApp', 'radarr', 'http://127.0.0.1:7878', ?, 1, ?, ?)`, secrets["extapp"], ts, ts); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO users (username, password_hash, role, totp_secret, created_at) VALUES ('alice', 'hash', 'owner', ?, ?)`, secrets["totp"], ts); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO webhooks (name, kind, url, events_csv, enabled, created_at, updated_at) VALUES ('LegacyHook', 'discord', ?, '*', 1, ?, ?)`, secrets["webhook"], ts, ts); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO iptv_playlists (name, url, enabled, created_at, updated_at) VALUES ('LegacyTV', ?, 1, ?, ?)`, secrets["playlist"], ts, ts); err != nil {
			return err
		}
		for _, kv := range [][3]string{
			{"metadata", "tmdb_api_key", secrets["tmdb"]},
			{"email", "password", secrets["smtp"]},
			{"vpn", "gluetun_api_key", secrets["vpn"]},
		} {
			enc, _ := json.Marshal(kv[2])
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)`, kv[0], kv[1], string(enc), ts); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed legacy plaintext: %v", err)
	}
	_ = mgr.Close()

	// Re-open: startup migration must seal every single plaintext row automatically.
	mgr2, err := Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "cache.db"))
	if err != nil {
		t.Fatalf("Open 2: %v", err)
	}
	defer mgr2.Close()

	// Verify every column now carries v1: ciphertext AND decrypts back to the original secret.
	checks := []struct {
		query string
		aad   string
		want  string
	}{
		{"SELECT api_key FROM indexers WHERE name='LegacyIdx'", "indexers.api_key", secrets["indexer"]},
		{"SELECT secret FROM download_clients WHERE name='LegacyClient'", "download_clients.secret", secrets["client"]},
		{"SELECT api_key FROM external_apps WHERE name='LegacyApp'", "external_apps.api_key", secrets["extapp"]},
		{"SELECT totp_secret FROM users WHERE username='alice'", "users.totp_secret", secrets["totp"]},
		{"SELECT url FROM webhooks WHERE name='LegacyHook'", "webhooks.url", secrets["webhook"]},
		{"SELECT url FROM iptv_playlists WHERE name='LegacyTV'", "iptv.source_url", secrets["playlist"]},
	}
	for _, tc := range checks {
		var stored string
		if err := mgr2.Main.QueryRowContext(ctx, tc.query).Scan(&stored); err != nil {
			t.Fatalf("%s: %v", tc.aad, err)
		}
		if !IsEncryptedSecret(stored) {
			t.Fatalf("%s was not migrated to v1: ciphertext: %q", tc.aad, stored)
		}
		got, err := mgr2.DecryptSecret(tc.aad, stored)
		if err != nil || got != tc.want {
			t.Fatalf("%s decrypt mismatch: got %q, err=%v", tc.aad, got, err)
		}
	}

	// Verify setting secrets were also encrypted.
	for _, ss := range [][3]string{
		{"metadata", "tmdb_api_key", secrets["tmdb"]},
		{"email", "password", secrets["smtp"]},
		{"vpn", "gluetun_api_key", secrets["vpn"]},
	} {
		var rawJSON string
		if err := mgr2.Main.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE namespace=? AND key=?`, ss[0], ss[1]).Scan(&rawJSON); err != nil {
			t.Fatalf("setting %s.%s: %v", ss[0], ss[1], err)
		}
		var stored string
		if err := json.Unmarshal([]byte(rawJSON), &stored); err != nil {
			t.Fatalf("unmarshal %s.%s: %v", ss[0], ss[1], err)
		}
		if !IsEncryptedSecret(stored) {
			t.Fatalf("setting %s.%s was not migrated: %q", ss[0], ss[1], stored)
		}
		if got := mgr2.MustDecryptSecret(ss[0]+"."+ss[1], stored); got != ss[2] {
			t.Fatalf("setting %s.%s decrypt mismatch: got %q, want %q", ss[0], ss[1], got, ss[2])
		}
	}

	// Vacuum + checkpoint into a clean DB file and assert ZERO plaintext bytes remain anywhere on disk.
	if _, err := mgr2.Main.ExecContext(ctx, "VACUUM"); err != nil {
		t.Fatalf("VACUUM: %v", err)
	}
	if _, err := mgr2.Main.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	rawDB, err := os.ReadFile(filepath.Join(dir, "main.db"))
	if err != nil {
		t.Fatalf("read main.db: %v", err)
	}
	for label, val := range secrets {
		if bytes.Contains(rawDB, []byte(val)) {
			t.Fatalf("RAW main.db CONTAINS PLAINTEXT %s SECRET!", label)
		}
	}
}

func TestSecretVaultEnvOverride(t *testing.T) {
	t.Setenv(vaultKeyEnvVar, "custom-operator-master-secret-for-docker")
	dir := t.TempDir()
	mgr, err := Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "cache.db"))
	if err != nil {
		t.Fatalf("Open with env key: %v", err)
	}
	defer mgr.Close()

	if mgr.VaultKeyPath() != "" {
		t.Fatalf("expected empty VaultKeyPath when VIBARR_MASTER_KEY is set, got %q", mgr.VaultKeyPath())
	}
	if _, err := os.Stat(filepath.Join(dir, vaultKeyFilename)); !os.IsNotExist(err) {
		t.Fatalf("expected no .vibarr.key file when VIBARR_MASTER_KEY is set")
	}

	ct := mgr.EncryptSecret("indexers.api_key", "env-key-secret")
	if got := mgr.MustDecryptSecret("indexers.api_key", ct); got != "env-key-secret" {
		t.Fatalf("env vault decrypt mismatch: got %q", got)
	}
}

func TestOpenWithRecoveryInitializesVault(t *testing.T) {
	dir := t.TempDir()
	mgr, _, err := OpenWithRecovery(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"), filepath.Join(dir, "backups"))
	if err != nil {
		t.Fatalf("OpenWithRecovery: %v", err)
	}
	defer mgr.Close()

	if mgr.VaultKeyPath() == "" {
		t.Fatal("OpenWithRecovery must initialize credential vault")
	}
	ct := mgr.EncryptSecret("indexers.api_key", "recovery-path-secret")
	if !IsEncryptedSecret(ct) {
		t.Fatalf("OpenWithRecovery did not encrypt secret: %q", ct)
	}
	if got := mgr.MustDecryptSecret("indexers.api_key", ct); got != "recovery-path-secret" {
		t.Fatalf("decrypt mismatch: got %q", got)
	}
}

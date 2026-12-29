package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
)

func readSupporterConfig(t *testing.T, conn *sql.DB) (sealed, headline string) {
	t.Helper()
	var raw string
	if err := conn.QueryRow("SELECT value_json FROM settings WHERE namespace = 'supporter' AND key = 'config'").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Headline string `json:"headline"`
		Sealed   string `json:"webhook_secret_sealed"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg.Sealed, cfg.Headline
}

func TestRestoreOnAnotherServerKeepsSupporterWebhookSecret(t *testing.T) {
	t.Setenv(vaultKeyEnvVar, "")
	t.Setenv(vaultPassphraseEnvVar, "")
	ctx := context.Background()
	const aad = "supporter.webhook_secret"
	src, err := openVaultTestDB(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := openVaultTestDB(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	putSetting(t, src, "email", "password", src.EncryptSecret("email.password", "mail secret"))
	putSetting(t, src, "supporter", "config", map[string]any{
		"headline":              "Thanks <3",
		"webhook_enabled":       true,
		"webhook_secret_sealed": src.EncryptSecret(aad, "whsec_test"),
	})

	snap := exportCopy(t, src)
	if n, err := dst.RekeySnapshotSecrets(ctx, snap, src.ExportVaultKeyForBackup()); err != nil || n != 0 {
		t.Fatalf("RekeySnapshotSecrets: unreadable=%d err=%v", n, err)
	}
	conn := openReadOnlyForTest(t, snap)
	sealed, headline := readSupporterConfig(t, conn)
	_ = conn.Close()
	if plain, err := dst.DecryptSecret(aad, sealed); err != nil || plain != "whsec_test" {
		t.Fatalf("webhook secret after restore = %q, err=%v", plain, err)
	}
	if !looksSealed(sealed) || headline != "Thanks <3" {
		t.Fatalf("sealed=%v headline=%q", looksSealed(sealed), headline)
	}

	// Sealed with a key nobody has: counted, so the restore report warns.
	lost, err := newSecretVaultFromKey([32]byte{1, 2, 3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Main.Exec("UPDATE settings SET value_json = json_set(value_json, '$.webhook_secret_sealed', ?) WHERE namespace = 'supporter'", lost.Encrypt(aad, "whsec_test")); err != nil {
		t.Fatal(err)
	}
	snap = exportCopy(t, src)
	if n, err := VerifySnapshotVaultReadable(ctx, snap, src.ExportVaultKeyForBackup()); err != nil || n != 1 {
		t.Fatalf("VerifySnapshotVaultReadable: unreadable=%d err=%v, want 1", n, err)
	}
	if n, err := dst.RekeySnapshotSecrets(ctx, snap, src.ExportVaultKeyForBackup()); err != nil || n != 1 {
		t.Fatalf("RekeySnapshotSecrets: unreadable=%d err=%v, want 1", n, err)
	}
}

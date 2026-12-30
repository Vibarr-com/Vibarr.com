package db

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openReadOnlyForTest(t *testing.T, path string) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite", SQLiteFileURI(path, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestNewInstallSealsWithWrappedRandomDataKey(t *testing.T) {
	t.Setenv(vaultKeyEnvVar, "")
	t.Setenv(vaultPassphraseEnvVar, "")
	dir := t.TempDir()
	mgr, err := openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer mgr.Close()

	keyFile, err := os.ReadFile(filepath.Join(dir, vaultKeyFilename))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(keyFile)) != hex.EncodeToString(mgr.vault.kek[:]) {
		t.Fatal("the key file must hold the master key")
	}
	if mgr.vault.dek == mgr.vault.kek {
		t.Fatal("a new installation must get its own random data key")
	}
	record := readMeta(t, mgr, vaultWrappedDEKMetaKey)
	if !strings.HasPrefix(record, vaultWrapPrefix+vaultKeyID(mgr.vault.kek)+":"+vaultKeyID(mgr.vault.dek)+":") {
		t.Fatalf("wrapped data key record has the wrong key ids: %q", record)
	}
	if strings.Contains(record, hex.EncodeToString(mgr.vault.dek[:])) || strings.Contains(record, base64.RawURLEncoding.EncodeToString(mgr.vault.dek[:])) {
		t.Fatal("the data key must never be stored in the clear")
	}
	if got := readMeta(t, mgr, vaultActiveKeyIDMetaKey); got != vaultKeyID(mgr.vault.dek) {
		t.Fatalf("active key id = %q", got)
	}
	if dek, ok := unwrapDEK(record, mgr.vault.kek); !ok || dek != mgr.vault.dek {
		t.Fatal("the stored record must unwrap to the data key")
	}

	sealed := mgr.EncryptSecret("indexers.api_key", "secret-under-data-key")
	if !strings.HasPrefix(sealed, vaultPrefix) {
		t.Fatalf("credential envelope changed: %q", sealed)
	}
	masterOnly, _ := newSecretVaultFromKey(mgr.vault.kek)
	if _, err := masterOnly.Decrypt("indexers.api_key", sealed); err == nil {
		t.Fatal("credentials must be sealed with the data key, not the master key")
	}
	if got, _ := base64.RawURLEncoding.DecodeString(mgr.ExportVaultKeyForBackup()); string(got) != string(mgr.vault.dek[:]) {
		t.Fatal("backups must carry the data key, never the master key")
	}
}

func TestWrappedDataKeyRejectsWrongMasterKeyAndTampering(t *testing.T) {
	var kek, other, dek [32]byte
	kek[0], other[0], dek[0] = 1, 2, 3
	record, err := wrapDEK(kek, dek)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := unwrapDEK(record, kek); !ok || got != dek {
		t.Fatal("unwrap with the right master key failed")
	}
	if _, ok := unwrapDEK(record, other); ok {
		t.Fatal("unwrap must fail with another master key")
	}
	parts := strings.SplitN(record, ":", 4)
	forged := parts[0] + ":" + parts[1] + ":" + vaultKeyID(other) + ":" + parts[3]
	if _, ok := unwrapDEK(forged, kek); ok {
		t.Fatal("a changed data key id must fail authentication")
	}
	payload := []byte(parts[3])
	if payload[5] == 'A' {
		payload[5] = 'B'
	} else {
		payload[5] = 'A'
	}
	if _, ok := unwrapDEK(parts[0]+":"+parts[1]+":"+parts[2]+":"+string(payload), kek); ok {
		t.Fatal("a changed payload must fail authentication")
	}
}

func TestUnknownDataKeyFormatStopsStartupUntouched(t *testing.T) {
	t.Setenv(vaultKeyEnvVar, "")
	t.Setenv(vaultPassphraseEnvVar, "")
	dir := t.TempDir()
	seedVaultSecrets(t, dir)
	mgr, err := openVaultTestDB(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	future := "kw9:" + strings.Repeat("A", 60)
	if _, err := mgr.Main.Exec(upsertSchemaMeta, vaultWrappedDEKMetaKey, future); err != nil {
		t.Fatal(err)
	}
	_ = mgr.Close()

	mgr, err = openVaultTestDB(t, dir)
	if err == nil {
		_ = mgr.Close()
		t.Fatal("Open succeeded with a data key format this build does not know")
	}
	if !errors.Is(err, ErrUnsupportedVaultVersion) {
		t.Fatalf("expected ErrUnsupportedVaultVersion, got %v", err)
	}
	conn := openReadOnlyForTest(t, filepath.Join(dir, "vibarr.db"))
	var got string
	if err := conn.QueryRow("SELECT value FROM schema_meta WHERE key = ?", vaultWrappedDEKMetaKey).Scan(&got); err != nil || got != future {
		t.Fatalf("refused start changed the data key record: %q %v", got, err)
	}
}

func TestDatabaseFromBeforeWrappedKeyKeepsItsCiphertext(t *testing.T) {
	t.Setenv(vaultKeyEnvVar, "")
	t.Setenv(vaultPassphraseEnvVar, "")
	dir := t.TempDir()
	mgr, err := openVaultTestDB(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	fileKey := mgr.vault.kek
	_ = mgr.Close()
	storedBefore := writeOlderReleaseDatabase(t, dir, fileKey, true)
	if err := os.WriteFile(filepath.Join(dir, vaultKeyFilename), []byte(hex.EncodeToString(fileKey[:])+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr, err = openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer mgr.Close()
	assertSecretsReadable(t, mgr)
	for aad, stored := range readStoredSecrets(t, mgr) {
		if stored != storedBefore[aad] {
			t.Fatalf("%s was rewritten", aad)
		}
	}
	if mgr.vault.dek != fileKey || mgr.vault.kek != fileKey {
		t.Fatal("the existing key must become the data key, wrapped under itself until the first key change")
	}
	if readMeta(t, mgr, vaultWrappedDEKMetaKey) == "" {
		t.Fatal("the data key must be recorded")
	}
}

func TestRestoredSnapshotCarriesThisServersWrappedKey(t *testing.T) {
	t.Setenv(vaultKeyEnvVar, "")
	t.Setenv(vaultPassphraseEnvVar, "")
	ctx := context.Background()
	srcDir, dstDir := t.TempDir(), t.TempDir()
	seedVaultSecrets(t, srcDir)
	src, err := openVaultTestDB(t, srcDir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := openVaultTestDB(t, dstDir)
	if err != nil {
		t.Fatal(err)
	}
	snapDir := t.TempDir()
	name, _, err := src.CreateVerifiedBackup(ctx, snapDir, "export")
	if err != nil {
		t.Fatalf("CreateVerifiedBackup: %v", err)
	}
	snap := filepath.Join(snapDir, name)
	if unreadable, err := dst.RekeySnapshotSecrets(ctx, snap, src.ExportVaultKeyForBackup()); err != nil || unreadable != 0 {
		t.Fatalf("RekeySnapshotSecrets: unreadable=%d err=%v", unreadable, err)
	}
	conn := openReadOnlyForTest(t, snap)
	var record, activeID string
	if err := conn.QueryRow("SELECT value FROM schema_meta WHERE key = ?", vaultWrappedDEKMetaKey).Scan(&record); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow("SELECT value FROM schema_meta WHERE key = ?", vaultActiveKeyIDMetaKey).Scan(&activeID); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if record != dst.vault.wrapped || activeID != vaultKeyID(dst.vault.dek) {
		t.Fatal("the re-keyed snapshot must carry this server's wrapped data key")
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}

	// The re-keyed snapshot opens as this server's database with this server's key file.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(filepath.Join(dstDir, "vibarr.db"+suffix))
	}
	data, err := os.ReadFile(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "vibarr.db"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	restored, err := openVaultTestDB(t, dstDir)
	if err != nil {
		t.Fatalf("Open restored snapshot: %v", err)
	}
	defer restored.Close()
	if got := restored.MustDecryptSecret("indexers.api_key", storedIndexerKey(t, dstDir)); got != "indexer-key-1234567890" {
		t.Fatalf("restored credential unreadable: %q", got)
	}
}

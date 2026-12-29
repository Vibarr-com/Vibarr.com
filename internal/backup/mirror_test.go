package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

var fastTestKDF = KDFParams{
	Time:      1,
	MemoryKiB: 8 * 1024,
	Threads:   1,
	ChunkSize: 64 * 1024,
}

func openMirrorTestDB(t *testing.T) (*db.Manager, string, string, string) {
	t.Helper()
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	backupsDir := filepath.Join(configDir, "backups")
	mirrorDir := filepath.Join(root, "external_mount", "vibarr_mirror")
	for _, d := range []string{configDir, backupsDir, mirrorDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	dbm, err := db.Open(filepath.Join(configDir, "vibarr.db"), filepath.Join(configDir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm, configDir, backupsDir, mirrorDir
}

func TestSaveMirrorConfigEncryptsPassphraseInVault(t *testing.T) {
	dbm, configDir, backupsDir, mirrorDir := openMirrorTestDB(t)
	ctx := context.Background()

	pass := "correct-horse-battery-mirror-99"
	saved, err := SaveMirrorConfig(ctx, dbm, configDir, backupsDir, MirrorConfig{
		Enabled:    true,
		TargetDir:  mirrorDir,
		KeepLast:   5,
		Passphrase: pass,
	})
	if err != nil {
		t.Fatalf("SaveMirrorConfig: %v", err)
	}
	if !saved.Enabled || !saved.HasPassphrase || saved.Passphrase != "" || saved.KeepLast != 5 {
		t.Fatalf("unexpected saved response: %+v", saved)
	}

	// Verify raw SQLite value_json is v1:... vault-encrypted and does NOT contain plaintext passphrase!
	var rawJSON string
	if err := dbm.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'backup' AND key = 'mirror_passphrase'",
	).Scan(&rawJSON); err != nil {
		t.Fatalf("query mirror_passphrase row: %v", err)
	}
	if strings.Contains(rawJSON, pass) {
		t.Fatalf("mirror_passphrase stored in plaintext in SQLite: %s", rawJSON)
	}
	var rawVal string
	if err := json.Unmarshal([]byte(rawJSON), &rawVal); err != nil || !db.IsEncryptedSecret(rawVal) {
		t.Fatalf("expected v1: vault envelope, got %q (err %v)", rawVal, err)
	}

	// CheckSnapshotCompatibility must succeed with the new vaultSetting entry.
	if err := db.CheckSnapshotCompatibility(ctx, dbm.Main); err != nil {
		t.Fatalf("CheckSnapshotCompatibility: %v", err)
	}

	// Subsequent update with empty Passphrase preserves stored passphrase.
	saved2, err := SaveMirrorConfig(ctx, dbm, configDir, backupsDir, MirrorConfig{
		Enabled:   true,
		TargetDir: mirrorDir,
		KeepLast:  3,
	})
	if err != nil || !saved2.HasPassphrase || saved2.KeepLast != 3 {
		t.Fatalf("SaveMirrorConfig preserve passphrase = %+v, err %v", saved2, err)
	}
}

func TestMirrorTargetValidationRejectsOverlapUnmountedAndHungMounts(t *testing.T) {
	_, configDir, backupsDir, mirrorDir := openMirrorTestDB(t)
	ctx := context.Background()

	// Reject relative path, configDir itself, child of configDir, backupsDir, parent of configDir, and missing unmounted dir.
	badPaths := []struct {
		path string
		want error
	}{
		{"relative/mirror", ErrMirrorTargetInvalid},
		{configDir, ErrMirrorTargetOverlap},
		{filepath.Join(configDir, "submirror"), ErrMirrorTargetOverlap},
		{backupsDir, ErrMirrorTargetOverlap},
		{filepath.Dir(configDir), ErrMirrorTargetOverlap},
		{filepath.Join(filepath.Dir(mirrorDir), "unmounted_missing_share"), ErrMirrorTargetInvalid},
	}
	for _, tc := range badPaths {
		err := ValidateMirrorTarget(ctx, tc.path, configDir, backupsDir, 500*time.Millisecond)
		if !errors.Is(err, tc.want) {
			t.Fatalf("ValidateMirrorTarget(%q) = %v, want %v", tc.path, err, tc.want)
		}
	}

	// Simulate hung network mount and verify ProbeTimeout fires cleanly.
	releaseProbe := make(chan struct{})
	defer close(releaseProbe)
	restoreHook := setMirrorTargetProbeHookForTest(func(string) error {
		<-releaseProbe
		return nil
	})
	defer restoreHook()

	err := ValidateMirrorTarget(ctx, mirrorDir, configDir, backupsDir, 40*time.Millisecond)
	if !errors.Is(err, ErrMirrorMountTimeout) {
		t.Fatalf("hung mount expected ErrMirrorMountTimeout, got %v", err)
	}
}

func TestSyncEncryptedMirrorEndToEndVerifyAndRetentionPrune(t *testing.T) {
	dbm, configDir, backupsDir, mirrorDir := openMirrorTestDB(t)
	ctx := context.Background()

	// Seed an owner account and a non-Vibarr file in mirrorDir that pruning must never delete.
	now := time.Now().UTC().Format(time.RFC3339)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO users (username, password_hash, role, created_at) VALUES ('admin', 'hash', 'owner', ?)",
			now,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	foreignFile := filepath.Join(mirrorDir, "family_photos.zip")
	if err := os.WriteFile(foreignFile, []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}

	pass := "off-disk-mirror-passphrase-2026"
	if _, err := SaveMirrorConfig(ctx, dbm, configDir, backupsDir, MirrorConfig{
		Enabled:    true,
		TargetDir:  mirrorDir,
		KeepLast:   2,
		Passphrase: pass,
	}); err != nil {
		t.Fatalf("SaveMirrorConfig: %v", err)
	}

	// Run 3 syncs with KeepLast=2 (using vault-loaded passphrase by leaving cfg.Passphrase empty!).
	var lastRes MirrorSyncResult
	for i := range 3 {
		res, err := SyncEncryptedMirror(ctx, dbm, configDir, backupsDir, "1.0.0-test", MirrorConfig{
			Enabled:   true,
			TargetDir: mirrorDir,
			KeepLast:  2,
			KDF:       &fastTestKDF,
		})
		if err != nil {
			t.Fatalf("SyncEncryptedMirror #%d: %v", i+1, err)
		}
		lastRes = res
		time.Sleep(5 * time.Millisecond)
	}

	if lastRes.Pruned != 1 || lastRes.MirroredFiles != 2 {
		t.Fatalf("after 3 syncs with keep_last=2: got Pruned=%d MirroredFiles=%d", lastRes.Pruned, lastRes.MirroredFiles)
	}

	// Foreign file must remain untouched, and no .partial files may remain.
	entries, err := os.ReadDir(mirrorDir)
	if err != nil {
		t.Fatal(err)
	}
	vbrCount := 0
	foundForeign := false
	for _, de := range entries {
		if strings.HasSuffix(de.Name(), ".partial") {
			t.Fatalf("leftover .partial file found: %s", de.Name())
		}
		if de.Name() == "family_photos.zip" {
			foundForeign = true
		}
		if strings.HasSuffix(de.Name(), ".vbrbak") {
			vbrCount++
		}
	}
	if !foundForeign || vbrCount != 2 {
		t.Fatalf("foundForeign=%v vbrCount=%d, want true and 2", foundForeign, vbrCount)
	}

	// Dry-run VerifyArchive on the mirrored .vbrbak must decrypt and pass SQLite integrity checks!
	f, err := os.Open(lastRes.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	vrep, err := VerifyArchive(ctx, f, t.TempDir(), pass)
	if err != nil {
		t.Fatalf("VerifyArchive on mirrored archive failed: %v", err)
	}
	if vrep.Manifest.AppVersion != "1.0.0-test" || vrep.Manifest.VaultKey != "" {
		t.Fatalf("unexpected VerifyArchive manifest: %+v", vrep.Manifest)
	}

	st := LoadMirrorStatus(ctx, dbm)
	if st.LastError != "" || st.LastFilename != lastRes.Filename || st.LastSizeBytes != lastRes.SizeBytes {
		t.Fatalf("unexpected persisted MirrorStatus: %+v", st)
	}
}

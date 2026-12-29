package backup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeAgedFile(t *testing.T, path string, age time.Duration) {
	t.Helper()
	if err := os.WriteFile(path, []byte("half-written"), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

// Leftovers of an interrupted sync must go away even when the next sync fails too.
func TestSyncEncryptedMirrorSweepsStalePartialsWhenSyncFails(t *testing.T) {
	dbm, configDir, backupsDir, mirrorDir := openMirrorTestDB(t)

	stale := filepath.Join(mirrorDir, "vibarr_mirror_20260101_010101_0a0b0c0d.vbrbak.partial")
	staleProbe := filepath.Join(mirrorDir, ".vibarr_mirror_probe_123456")
	fresh := filepath.Join(mirrorDir, "vibarr_mirror_20260101_020202_0a0b0c0d.vbrbak.partial")
	foreign := filepath.Join(mirrorDir, "holiday.mkv.partial")
	writeAgedFile(t, stale, 3*time.Hour)
	writeAgedFile(t, staleProbe, 3*time.Hour)
	writeAgedFile(t, fresh, time.Minute)
	writeAgedFile(t, foreign, 3*time.Hour)

	// No owner account yet, so the export step fails after the target was accepted.
	if _, err := SyncEncryptedMirror(context.Background(), dbm, configDir, backupsDir, "1.0.0-test", MirrorConfig{
		Enabled:    true,
		TargetDir:  mirrorDir,
		Passphrase: "off-disk-mirror-passphrase-2026",
		KDF:        &fastTestKDF,
	}); err == nil {
		t.Fatal("expected the sync to fail without an owner account")
	}
	for _, gone := range []string{stale, staleProbe} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Errorf("stale leftover %s still present (err %v)", filepath.Base(gone), err)
		}
	}
	for _, kept := range []string{fresh, foreign} {
		if _, err := os.Lstat(kept); err != nil {
			t.Errorf("%s must be left alone: %v", filepath.Base(kept), err)
		}
	}
}

// A leftover that fills the disk must not block every later sync.
func TestSyncEncryptedMirrorRecoversWhenStalePartialFillsTheDisk(t *testing.T) {
	dbm, configDir, backupsDir, mirrorDir := openMirrorTestDB(t)
	seedMirrorOwner(t, dbm)

	stale := filepath.Join(mirrorDir, "vibarr_mirror_20260101_010101_0a0b0c0d.vbrbak.partial")
	writeAgedFile(t, stale, 3*time.Hour)
	restore := setMirrorTargetProbeHookForTest(func(string) error {
		if _, err := os.Lstat(stale); err == nil {
			return fmt.Errorf("%w: target volume is full", ErrMirrorTargetInvalid)
		}
		return nil
	})
	defer restore()

	res, err := SyncEncryptedMirror(context.Background(), dbm, configDir, backupsDir, "1.0.0-test", MirrorConfig{
		Enabled:    true,
		TargetDir:  mirrorDir,
		Passphrase: "off-disk-mirror-passphrase-2026",
		KDF:        &fastTestKDF,
	})
	if err != nil {
		t.Fatalf("sync stayed blocked by a stale leftover: %v", err)
	}
	if _, err := os.Stat(res.Path); err != nil {
		t.Fatalf("mirrored archive missing: %v", err)
	}
}

package backup

import (
	"context"
	"errors"
	"testing"
)

// An archive that does not fit must be refused before anything is written to the target.
func TestSyncEncryptedMirrorRefusesArchiveLargerThanFreeSpace(t *testing.T) {
	dbm, configDir, backupsDir, mirrorDir := openMirrorTestDB(t)
	seedMirrorOwner(t, dbm)

	prev := mirrorFreeBytes
	mirrorFreeBytes = func(string) (uint64, error) { return minMirrorFreeBytes + 16, nil }
	defer func() { mirrorFreeBytes = prev }()

	_, err := SyncEncryptedMirror(context.Background(), dbm, configDir, backupsDir, "1.0.0-test", MirrorConfig{
		Enabled:    true,
		TargetDir:  mirrorDir,
		Passphrase: "off-disk-mirror-passphrase-2026",
		KDF:        &fastTestKDF,
	})
	if !errors.Is(err, ErrMirrorTargetInvalid) {
		t.Fatalf("sync on a nearly full target = %v, want a not-enough-space refusal", err)
	}
	if n := countMirrorArchives(t, mirrorDir); n != 0 {
		t.Fatalf("%d mirror archive files left on the full target", n)
	}
}

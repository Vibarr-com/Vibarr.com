package backup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A copy that arrived damaged must not count as a backup, and must not push out the last good one.
func TestSyncEncryptedMirrorKeepsGoodCopyWhenNewCopyIsDamaged(t *testing.T) {
	dbm, configDir, backupsDir, mirrorDir := openMirrorTestDB(t)
	seedMirrorOwner(t, dbm)
	ctx := context.Background()
	cfg := MirrorConfig{
		Enabled:    true,
		TargetDir:  mirrorDir,
		KeepLast:   1,
		Passphrase: "off-disk-mirror-passphrase-2026",
		KDF:        &fastTestKDF,
	}
	good, err := SyncEncryptedMirror(ctx, dbm, configDir, backupsDir, "1.0.0-test", cfg)
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}

	prevSync := syncDirHook
	defer func() { syncDirHook = prevSync }()
	syncDirHook = func(dir string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, de := range entries {
			if de.Name() == good.Filename || !strings.HasSuffix(de.Name(), ".vbrbak") {
				continue
			}
			p := filepath.Join(dir, de.Name())
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			raw[len(raw)-1] ^= 0xff
			if err := os.WriteFile(p, raw, 0o600); err != nil {
				return err
			}
		}
		return prevSync(dir)
	}

	if _, err := SyncEncryptedMirror(ctx, dbm, configDir, backupsDir, "1.0.0-test", cfg); err == nil {
		t.Error("sync reported success for a damaged copy")
	}
	if _, err := os.Stat(good.Path); err != nil {
		t.Fatalf("the last good copy was removed: %v", err)
	}
	if n := countMirrorArchives(t, mirrorDir); n != 1 {
		t.Fatalf("%d archive files in the mirror, want only the good one", n)
	}
}

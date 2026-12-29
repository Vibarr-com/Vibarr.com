package backup

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func seedMirrorOwner(t *testing.T, dbm *db.Manager) {
	t.Helper()
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO users (username, password_hash, role, created_at) VALUES ('admin', 'hash', 'owner', ?)",
			time.Now().UTC().Format(time.RFC3339),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func countMirrorArchives(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, de := range entries {
		if strings.Contains(de.Name(), ".vbrbak") {
			n++
		}
	}
	return n
}

// A mirror folder that stops being the same folder while the archive is built
// (share unmounted, link re-pointed) must not receive the archive.
func TestSyncEncryptedMirrorRefusesTargetThatChangedDuringExport(t *testing.T) {
	dbm, configDir, backupsDir, mirrorDir := openMirrorTestDB(t)
	ctx := context.Background()
	seedMirrorOwner(t, dbm)

	elsewhere := filepath.Join(filepath.Dir(mirrorDir), "local_disk")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(mirrorDir), "mount_point")
	if err := os.Symlink(mirrorDir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	for _, tc := range []struct {
		name   string
		swapTo string
	}{
		{"another folder", elsewhere},
		{"local backups folder", backupsDir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(mirrorDir, link); err != nil {
				t.Fatal(err)
			}
			mirrorAfterExportHook = func() {
				_ = os.Remove(link)
				if err := os.Symlink(tc.swapTo, link); err != nil {
					t.Errorf("swap link: %v", err)
				}
			}
			defer func() { mirrorAfterExportHook = nil }()

			_, err := SyncEncryptedMirror(ctx, dbm, configDir, backupsDir, "1.0.0-test", MirrorConfig{
				Enabled:    true,
				TargetDir:  link,
				KeepLast:   2,
				Passphrase: "off-disk-mirror-passphrase-2026",
				KDF:        &fastTestKDF,
			})
			if err == nil {
				t.Fatal("sync succeeded although the mirror folder changed underneath it")
			}
			if !errors.Is(err, ErrMirrorTargetInvalid) && !errors.Is(err, ErrMirrorTargetOverlap) {
				t.Fatalf("unexpected error: %v", err)
			}
			for _, dir := range []string{tc.swapTo, mirrorDir} {
				if n := countMirrorArchives(t, dir); n != 0 {
					t.Fatalf("%d mirror archive files written to %s", n, filepath.Base(dir))
				}
			}
			if st := LoadMirrorStatus(ctx, dbm); st.LastError == "" {
				t.Fatal("failed sync left no error in the mirror status")
			}
		})
	}
}

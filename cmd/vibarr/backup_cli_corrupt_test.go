package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/db"
)

const corruptTestPassphrase = "corrupt-recovery-passphrase-2026"

// makeArchive builds an archive with one owner, one title and one uploaded IPTV playlist.
func makeArchive(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	srcDir := t.TempDir()
	dbm, err := db.Open(filepath.Join(srcDir, "vibarr.db"), filepath.Join(srcDir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner1', 'hash', 'owner', '2026-01-01T00:00:00Z')"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 7, 'Recovered Title', 2026, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcDir, "iptv"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "iptv", "playlist-1.m3u"), []byte("#EXTM3U\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, _, err := backup.ExportArchive(ctx, dbm, srcDir, t.TempDir(), "0.0.229", corruptTestPassphrase, backup.KDFParams{Time: 1, MemoryKiB: 8 * 1024, Threads: 1})
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	return out
}

// corruptedConfigDir is a config folder whose vibarr.db no longer opens.
func corruptedConfigDir(t *testing.T) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.Close()
	garbage := bytes.Repeat([]byte("not a sqlite database page "), 4096)
	for _, sfx := range []string{"-wal", "-shm"} {
		_ = os.Remove(filepath.Join(dir, "vibarr.db"+sfx))
	}
	if err := os.WriteFile(filepath.Join(dir, "vibarr.db"), garbage, 0o600); err != nil {
		t.Fatal(err)
	}
	if m, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db")); err == nil {
		_ = m.Close()
		t.Fatal("test setup: the corrupted database still opens")
	}
	return dir, garbage
}

func TestBackupCLIRestoresOverCorruptedDatabase(t *testing.T) {
	archive := makeArchive(t)
	dir, garbage := corruptedConfigDir(t)
	t.Setenv("VIBARR_BACKUP_PASSPHRASE", corruptTestPassphrase)

	var out, errBuf bytes.Buffer
	code := runBackupCLI([]string{"restore", "--file", archive, "--config-dir", dir}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), `"restored": true`) {
		t.Fatalf("restore over corrupted db: exit=%d out=%s err=%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "damaged database file set aside") {
		t.Fatalf("expected a set-aside notice, got %q", errBuf.String())
	}

	aside, _ := filepath.Glob(filepath.Join(dir, "backups", "damaged_*_vibarr.db"))
	if len(aside) != 1 {
		t.Fatalf("damaged file must be kept, found %v", aside)
	}
	if b, _ := os.ReadFile(aside[0]); !bytes.Equal(b, garbage) {
		t.Fatal("the set-aside file must be the original damaged bytes")
	}

	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("open restored db: %v", err)
	}
	defer dbm.Close()
	var title string
	if err := dbm.Main.QueryRow("SELECT title FROM titles LIMIT 1").Scan(&title); err != nil || title != "Recovered Title" {
		t.Fatalf("restored title = %q (%v)", title, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "iptv", "playlist-1.m3u")); err != nil || string(b) != "#EXTM3U\n" {
		t.Fatalf("uploaded playlist not restored: %q %v", b, err)
	}
	if backup.JournalPresent(dir) {
		t.Fatal("restore journal left behind")
	}
}

func TestBackupCLIFailedRestoreKeepsDamagedDatabaseInPlace(t *testing.T) {
	archive := makeArchive(t)
	dir, garbage := corruptedConfigDir(t)
	t.Setenv("VIBARR_BACKUP_PASSPHRASE", "this-is-the-wrong-passphrase")

	var out, errBuf bytes.Buffer
	if code := runBackupCLI([]string{"restore", "--file", archive, "--config-dir", dir}, &out, &errBuf); code == 0 {
		t.Fatalf("wrong passphrase must fail, out=%s", out.String())
	}
	if !strings.Contains(errBuf.String(), "bad_passphrase_or_tampered") {
		t.Fatalf("unexpected error output %q", errBuf.String())
	}
	// The damaged file goes back where it was so normal startup recovery still sees it.
	if b, _ := os.ReadFile(filepath.Join(dir, "vibarr.db")); !bytes.Equal(b, garbage) {
		t.Fatal("damaged database must be put back after a failed restore")
	}
	if aside, _ := filepath.Glob(filepath.Join(dir, "backups", "damaged_*")); len(aside) != 0 {
		t.Fatalf("nothing should stay set aside: %v", aside)
	}
}

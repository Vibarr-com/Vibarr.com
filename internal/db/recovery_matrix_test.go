package db_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

// seedRecoveryFixture creates a populated main DB (several hundred pages), takes a verified backup, adds
// post-backup rows, and closes cleanly. It returns the paths plus the row count present in the backup.
func seedRecoveryFixture(t *testing.T) (mainPath, actPath, backupsDir string, titlesInBackup int) {
	t.Helper()
	dir := t.TempDir()
	mainPath = filepath.Join(dir, "vibarr.db")
	actPath = filepath.Join(dir, "activity.db")
	backupsDir = filepath.Join(dir, "backups")
	dbm, err := db.Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', '2026-12-12T00:00:00Z')"); err != nil {
			return err
		}
		for i := 0; i < 3000; i++ {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO titles (media_type, tmdb_id, title, year, overview, created_at, updated_at) VALUES ('movie', ?, ?, 2016, ?, '2026-12-12T00:00:00Z', '2026-12-12T00:00:00Z')",
				1000+i, fmt.Sprintf("Fixture Title %d", i), fmt.Sprintf("overview %0400d", i)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	titlesInBackup = 3000
	if _, _, err := dbm.CreateVerifiedBackup(ctx, backupsDir, "auto"); err != nil {
		t.Fatalf("CreateVerifiedBackup: %v", err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return mainPath, actPath, backupsDir, titlesInBackup
}

// A main database damaged in the ways real disks damage files (zero-length after a full disk or an
// interrupted copy, truncated tail, zeroed header, overwritten pages) must never be opened as if it were
// healthy: boot recovery has to quarantine it and restore the newest verified backup.
func TestOpenWithRecoveryDamageMatrix(t *testing.T) {
	cases := []struct {
		name   string
		damage func(t *testing.T, mainPath string)
	}{
		{"truncated_to_zero_bytes", func(t *testing.T, p string) {
			if err := os.Truncate(p, 0); err != nil {
				t.Fatal(err)
			}
		}},
		{"truncated_to_half", func(t *testing.T, p string) {
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(p, fi.Size()/2); err != nil {
				t.Fatal(err)
			}
		}},
		{"truncated_mid_page", func(t *testing.T, p string) {
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(p, fi.Size()/2+1234); err != nil {
				t.Fatal(err)
			}
		}},
		{"header_zeroed", func(t *testing.T, p string) {
			overwriteAt(t, p, 0, make([]byte, 100))
		}},
		{"first_page_zeroed", func(t *testing.T, p string) {
			overwriteAt(t, p, 0, make([]byte, 4096))
		}},
		{"middle_pages_overwritten", func(t *testing.T, p string) {
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			junk := make([]byte, 64*1024)
			for i := range junk {
				junk[i] = byte(i*31 + 7)
			}
			overwriteAt(t, p, (fi.Size()/2)&^4095, junk)
		}},
		{"file_deleted", func(t *testing.T, p string) {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mainPath, actPath, backupsDir, want := seedRecoveryFixture(t)
			tc.damage(t, mainPath)

			dbm, rep, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
			if err != nil {
				t.Fatalf("OpenWithRecovery returned an error instead of restoring the verified backup: %v", err)
			}
			defer dbm.Close()
			var titles, users int
			if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM titles").Scan(&titles); err != nil {
				t.Fatalf("count titles: %v", err)
			}
			if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM users").Scan(&users); err != nil {
				t.Fatalf("count users: %v", err)
			}
			if titles != want || users != 1 {
				t.Fatalf("after %s the server booted with %d titles / %d users (want %d / 1): library silently lost; report=%+v",
					tc.name, titles, users, want, rep)
			}
			if !rep.MainRecovered {
				t.Fatalf("expected MainRecovered report, got %+v", rep)
			}
		})
	}
}

func overwriteAt(t *testing.T, path string, off int64, data []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt(data, off); err != nil {
		t.Fatal(err)
	}
}

// A first run (no database, no backups) and an empty database with only unusable files in backups/
// must still start with a fresh schema and report no recovery.
func TestOpenWithRecoveryFreshInstallStaysFresh(t *testing.T) {
	for _, withJunkBackup := range []bool{false, true} {
		dir := t.TempDir()
		mainPath := filepath.Join(dir, "vibarr.db")
		backupsDir := filepath.Join(dir, "backups")
		if withJunkBackup {
			if err := os.MkdirAll(backupsDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(backupsDir, "vibarr_auto_20260101_000000.db"), []byte("not sqlite"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(mainPath, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		dbm, rep, err := db.OpenWithRecovery(mainPath, filepath.Join(dir, "activity.db"), backupsDir)
		if err != nil {
			t.Fatalf("junkBackup=%v: fresh open failed: %v", withJunkBackup, err)
		}
		if rep.MainRecovered || rep.MainQuarantine != "" {
			t.Errorf("junkBackup=%v: fresh install reported a recovery: %+v", withJunkBackup, rep)
		}
		var users int
		if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM users").Scan(&users); err != nil || users != 0 {
			t.Errorf("junkBackup=%v: want empty users table, got %d err=%v", withJunkBackup, users, err)
		}
		_ = dbm.Close()
	}
}

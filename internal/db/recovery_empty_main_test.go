package db_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

// usedConfigDir leaves a config folder that a server has run in: main and activity databases with data.
func usedConfigDir(t *testing.T) (dir, mainPath, actPath string) {
	t.Helper()
	dir = t.TempDir()
	mainPath = filepath.Join(dir, "vibarr.db")
	actPath = filepath.Join(dir, "activity.db")
	dbm, _, err := db.OpenWithRecovery(mainPath, actPath, filepath.Join(dir, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := dbm.WriteActivity(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO events (type, ts) VALUES ('system.started', '2026-01-01T00:00:00Z')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}
	return dir, mainPath, actPath
}

// A main database that vanished or was cut to zero bytes (full disk, interrupted copy) in a folder that
// was in use must not turn into a fresh install with an open setup wizard when there is no backup.
func TestStartRefusesWhenMainDatabaseVanishedAndNoBackupExists(t *testing.T) {
	for _, mode := range []string{"empty", "missing"} {
		t.Run(mode, func(t *testing.T) {
			dir, mainPath, actPath := usedConfigDir(t)
			for _, suffix := range []string{"", "-wal", "-shm"} {
				_ = os.Remove(mainPath + suffix)
			}
			if mode == "empty" {
				if err := os.WriteFile(mainPath, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			actBefore, err := os.Stat(actPath)
			if err != nil {
				t.Fatal(err)
			}

			dbm, _, err := db.OpenWithRecovery(mainPath, actPath, filepath.Join(dir, "backups"))
			if err == nil {
				_ = dbm.Close()
				t.Fatal("started with an empty database although the folder was in use")
			}
			if !strings.Contains(err.Error(), db.StartEmptyEnv) {
				t.Fatalf("error does not name the way out: %v", err)
			}
			fi, statErr := os.Stat(mainPath)
			switch mode {
			case "empty":
				if statErr != nil || fi.Size() != 0 {
					t.Fatalf("empty main database was changed: %v %v", fi, statErr)
				}
			case "missing":
				if !os.IsNotExist(statErr) {
					t.Fatalf("a new main database was created: %v", statErr)
				}
			}
			if actAfter, err := os.Stat(actPath); err != nil || actAfter.Size() != actBefore.Size() {
				t.Fatalf("activity database was changed: %v", err)
			}

			t.Setenv(db.StartEmptyEnv, "1")
			dbm, _, err = db.OpenWithRecovery(mainPath, actPath, filepath.Join(dir, "backups"))
			if err != nil {
				t.Fatalf("explicit fresh start refused: %v", err)
			}
			_ = dbm.Close()
		})
	}
}

func TestFirstStartInNewFolderStillWorks(t *testing.T) {
	dir := t.TempDir()
	dbm, _, err := db.OpenWithRecovery(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"), filepath.Join(dir, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.Close()
}

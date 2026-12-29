package db_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

// prepareOlderGoodBackup leaves one verified backup ten days old, a newer backup that fails verification,
// and a damaged main database.
func prepareOlderGoodBackup(t *testing.T) (mainPath, actPath, backupsDir string, want int) {
	t.Helper()
	mainPath, actPath, backupsDir, want = seedRecoveryFixture(t)
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-10 * 24 * time.Hour)
	var good string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".db") {
			good = filepath.Join(backupsDir, e.Name())
			if err := os.Chtimes(good, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	if good == "" {
		t.Fatal("fixture made no .db backup")
	}
	data, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupsDir, "vibarr-newer.db"), data[:len(data)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	overwriteAt(t, mainPath, 0, make([]byte, 4096))
	return mainPath, actPath, backupsDir, want
}

func TestBootRecoveryRefusesMuchOlderBackupWithoutConsent(t *testing.T) {
	t.Setenv(db.AllowOlderBackupEnv, "")
	mainPath, actPath, backupsDir, _ := prepareOlderGoodBackup(t)
	before, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	dbm, rep, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err == nil {
		dbm.Close()
		t.Fatalf("a backup ten days older than a failed newer one was restored silently: %+v", rep)
	}
	if !strings.Contains(err.Error(), db.AllowOlderBackupEnv) {
		t.Fatalf("error does not tell the user the way out: %v", err)
	}
	after, err := os.ReadFile(mainPath)
	if err != nil || string(after) != string(before) {
		t.Fatalf("damaged database was moved or changed although nothing was restored: %v", err)
	}
}

func TestBootRecoveryRestoresOlderBackupWhenAllowed(t *testing.T) {
	t.Setenv(db.AllowOlderBackupEnv, "1")
	mainPath, actPath, backupsDir, want := prepareOlderGoodBackup(t)
	dbm, rep, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	var titles int
	if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM titles").Scan(&titles); err != nil || titles != want {
		t.Fatalf("titles = %d (%v), want %d", titles, err, want)
	}
	if !rep.MainRecovered || rep.MainSkippedNewer != 1 || rep.MainBackupTime.IsZero() {
		t.Fatalf("report does not say an older backup was used: %+v", rep)
	}
}

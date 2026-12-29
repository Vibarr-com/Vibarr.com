package backup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestRestoreDatabaseNewerRefusalNeverInstallsStagedOnRestart(t *testing.T) {
	ctx := context.Background()
	dbm, backupsDir := openTestDB(t)
	configDir := filepath.Dir(backupsDir)
	seedOwnerAndTitle(t, dbm, "State B Archive")

	out, _, _, err := ExportArchive(ctx, dbm, configDir, filepath.Join(backupsDir, ".tmp"), "test", "newer-refusal-passphrase", testKDF)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(out)

	if _, err := dbm.Main.ExecContext(ctx, "UPDATE titles SET title = 'State A Live'"); err != nil {
		t.Fatal(err)
	}

	prevRestore := restoreMainHook
	prevClear := clearJournalHook
	t.Cleanup(func() {
		restoreMainHook = prevRestore
		clearJournalHook = prevClear
	})
	restoreMainHook = func(context.Context, *db.Manager, string) error {
		return db.ErrDatabaseNewer
	}
	clearJournalHook = func(string) error {
		return errors.New("injected clear failure")
	}

	_, err = Restore(ctx, dbm, bytes.NewReader(archive), RestoreOptions{
		BackupsDir: backupsDir,
		ConfigDir:  configDir,
		MainDBPath: filepath.Join(configDir, "vibarr.db"),
		Passphrase: "newer-refusal-passphrase",
	})
	if err == nil {
		t.Fatal("expected Restore to fail on ErrDatabaseNewer + clearJournal failure")
	}

	// Simulate restart reconciliation with real clearJournalHook.
	clearJournalHook = prevClear
	_ = dbm.Close()

	res, err := ReconcileInterruptedRestore(configDir)
	if err != nil {
		t.Fatalf("ReconcileInterruptedRestore: %v", err)
	}
	if !res.Found || JournalPresent(configDir) {
		t.Fatalf("expected journal reconciled and cleared, got %+v", res)
	}
	if got := openTitle(t, configDir); got != "State A Live" {
		t.Fatalf("refused older archive overwrote live DB on restart: got %q, want %q", got, "State A Live")
	}
}

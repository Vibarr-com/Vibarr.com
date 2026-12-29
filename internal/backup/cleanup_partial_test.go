package backup

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A crash or kill -9 while a snapshot is being written leaves "<name>.db.partial" (plus its rollback
// journal) directly in backups/. Each one is as large as the whole database and nothing else removes it,
// so the sweep must: published backups and unrelated files stay.
func TestCleanStaleTempFilesRemovesOrphanedPartialSnapshots(t *testing.T) {
	dir := t.TempDir()
	write := func(name string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	keep := []string{
		write("vibarr_auto_20261214_083006_2b55bbee.db"),
		write("vibarr_manual_20261211_021907.db"),
		write("notes.partial"),
		write("my.db.partial.txt"),
	}
	fresh := write("vibarr_manual_20261215_020021_976aa8fa.db.partial")
	stale := write("vibarr_auto_20261215_015909_75ceb40d.db.partial")
	staleJournal := write("vibarr_auto_20261215_015909_75ceb40d.db.partial-journal")
	past := time.Now().Add(-2 * time.Hour)
	for _, p := range []string{stale, staleJournal} {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
	}

	// Periodic sweep: only partials older than the cutoff go (a backup may be in flight right now).
	if n := CleanStaleTempFiles(dir, time.Hour); n != 2 {
		t.Fatalf("periodic sweep removed %d files, want 2 (stale partial + its journal)", n)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("in-flight partial must survive the periodic sweep: %v", err)
	}
	// Startup sweep: nothing can be in flight, so every partial goes.
	if n := CleanStaleTempFiles(dir, 0); n != 1 {
		t.Fatalf("startup sweep removed %d files, want 1", n)
	}
	for _, p := range []string{fresh, stale, staleJournal} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s should be gone (err=%v)", filepath.Base(p), err)
		}
	}
	for _, p := range keep {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s must never be removed: %v", filepath.Base(p), err)
		}
	}
}

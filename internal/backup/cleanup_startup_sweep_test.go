package backup

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCleanStaleTempFilesStartupSweep(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, ".tmp")
	if err := os.MkdirAll(filepath.Join(tmp, "subdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"vfy_abc.db", "vfy_abc.db.decstream", "export_x.vbrbak"} {
		if err := os.WriteFile(filepath.Join(tmp, n), []byte("plaintext"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := filepath.Join(tmp, "rst_old.db")
	_ = os.WriteFile(old, []byte("x"), 0o600)
	past := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(old, past, past)

	// Hourly sweep only removes the old file; fresh in-flight files stay.
	if n := CleanStaleTempFiles(dir, time.Hour); n != 1 {
		t.Fatalf("want 1 stale file removed, got %d", n)
	}
	// Startup sweep (olderThan=0) removes everything, even files written this instant.
	if n := CleanStaleTempFiles(dir, 0); n != 3 {
		t.Fatalf("want 3 removed on startup sweep, got %d", n)
	}
	if _, err := os.Stat(filepath.Join(tmp, "subdir")); err != nil {
		t.Fatal("directories must be left alone")
	}
	// Missing .tmp is a no-op.
	if n := CleanStaleTempFiles(filepath.Join(dir, "nope"), 0); n != 0 {
		t.Fatalf("missing dir: %d", n)
	}
}

package logring

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Log lines carry usernames, file paths and release names, so the log folder and files are
// readable by the owning account only.
func TestLogFolderAndFilesAreOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes")
	}
	dir := t.TempDir()
	// A folder and file left group- and world-readable by an earlier version are tightened too.
	if err := os.Mkdir(filepath.Join(dir, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "logs", "vibarr.log"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ring := New(10)
	mgr := NewManager(nil, ring, dir)
	defer mgr.Close()
	ring.Append("info", "test", "one line", nil)

	for _, p := range []string{filepath.Join(dir, "logs"), filepath.Join(dir, "logs", "vibarr.log")} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm&0o077 != 0 {
			t.Errorf("%s has mode %04o, want no group or other access", p, perm)
		}
	}
}

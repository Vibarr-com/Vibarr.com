//go:build unix

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestBackupCLIRestoreOwnershipPreservation(t *testing.T) {
	dir := t.TempDir()
	subDir := filepath.Join(dir, "backups")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(dir, "vibarr.db")
	nestedFile := filepath.Join(subDir, "keep.vbrbak")
	for _, p := range []string{dbFile, nestedFile} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Non-root execution must be a no-op.
	var errBuf bytes.Buffer
	called := 0
	restoreConfigDirOwnershipWith(dir, &errBuf, func() int { return 1000 }, func(string, int, int) error {
		called++
		return nil
	})
	if called != 0 || errBuf.Len() != 0 {
		t.Fatalf("non-root run called lchown %d times, stderr=%q", called, errBuf.String())
	}

	// Root execution with mismatched entries must lchown every child to the configDir owner
	// without touching configDir itself, and warn without failing if lchown returns an error.
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("expected *syscall.Stat_t")
	}
	wantUID := int(st.Uid) + 1
	wantGID := int(st.Gid) + 1

	var chowned []string
	restoreDirOwnership(dir, wantUID, wantGID, &errBuf, func(path string, uid, gid int) error {
		if uid != wantUID || gid != wantGID {
			t.Errorf("lchown(%q) got (%d, %d), want (%d, %d)", path, uid, gid, wantUID, wantGID)
		}
		chowned = append(chowned, path)
		if path == dbFile {
			return errors.New("operation not permitted")
		}
		return nil
	})

	if len(chowned) != 3 {
		t.Fatalf("expected 3 chowned entries (backups, vibarr.db, keep.vbrbak), got %v", chowned)
	}
	for _, p := range chowned {
		if p == dir {
			t.Fatalf("configDir itself should not be chowned")
		}
	}
	if !strings.Contains(errBuf.String(), "warning: could not restore ownership on "+dbFile) {
		t.Fatalf("expected non-fatal warning in stderr, got %q", errBuf.String())
	}
}

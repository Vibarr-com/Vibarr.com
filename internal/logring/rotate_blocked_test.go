package logring

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotationKeepsLiveLogWhenRenameFails(t *testing.T) {
	dir := t.TempDir()
	ring := New(100)
	mgr := NewManager(nil, ring, dir)
	defer mgr.Close()

	ring.Append("info", "test", "line written before rotation", nil)
	base := filepath.Join(dir, "logs", "vibarr.log")
	if fi, err := os.Stat(base); err != nil || fi.Size() == 0 {
		t.Fatalf("expected live log to be written: %v", err)
	}
	// A non-empty folder in the backup's place makes the rename fail, as an open file does on Windows.
	if err := os.MkdirAll(filepath.Join(base+".1", "held"), 0o700); err != nil {
		t.Fatal(err)
	}

	mgr.fileMu.Lock()
	mgr.rotateLocked(Config{MaxFileMB: 1, MaxBackups: 1})
	mgr.fileMu.Unlock()
	ring.Append("info", "test", "line written after rotation", nil)

	data, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "line written before rotation") {
		t.Fatalf("live log was truncated although it could not be rotated: %q", data)
	}
	if !strings.Contains(string(data), "line written after rotation") {
		t.Fatalf("new lines are not written after a failed rotation: %q", data)
	}
}

func TestFailedRotationPreservesBackupsAndEnforcesHardCap(t *testing.T) {
	dir := t.TempDir()
	ring := New(100)
	mgr := NewManager(nil, ring, dir)
	defer mgr.Close()

	base := filepath.Join(dir, "logs", "vibarr.log")
	ring.Append("info", "test", "seed line", nil)
	if err := os.WriteFile(base+".1", []byte("backup one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base+".2", []byte("backup two\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Simulate an open-file lock on the live log (Windows rename failure).
	mgr.renameFn = func(oldPath, newPath string) error {
		if oldPath == base {
			return os.ErrPermission
		}
		return os.Rename(oldPath, newPath)
	}

	mgr.fileMu.Lock()
	mgr.rotateLocked(Config{MaxFileMB: 1, MaxBackups: 2})
	mgr.fileMu.Unlock()

	// Existing backups must remain completely untouched when live rename fails.
	b1, err := os.ReadFile(base + ".1")
	if err != nil || string(b1) != "backup one\n" {
		t.Fatalf("expected backup .1 preserved, got %q err=%v", string(b1), err)
	}
	b2, err := os.ReadFile(base + ".2")
	if err != nil || string(b2) != "backup two\n" {
		t.Fatalf("expected backup .2 preserved, got %q err=%v", string(b2), err)
	}

	// Past the 4x hard ceiling, a failed rotation must fall back to truncation so disk cannot fill forever.
	mgr.fileMu.Lock()
	if mgr.file != nil {
		_ = mgr.file.Close()
		mgr.file = nil
	}
	if err := os.WriteFile(base, make([]byte, 4*1024*1024+1024), 0o600); err != nil {
		mgr.fileMu.Unlock()
		t.Fatal(err)
	}
	mgr.rotateLocked(Config{MaxFileMB: 1, MaxBackups: 2})
	mgr.fileMu.Unlock()

	fi, err := os.Stat(base)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() >= 4*1024*1024 {
		t.Fatalf("expected live log past 4x cap to truncate on failed rotation, size=%d", fi.Size())
	}
}

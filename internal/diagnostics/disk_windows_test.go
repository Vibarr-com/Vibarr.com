//go:build windows

package diagnostics

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestFolderWithTheReadOnlyAttributeIsStillWritable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Videos")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.SetFileAttributes(p, syscall.FILE_ATTRIBUTE_READONLY); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.SetFileAttributes(p, syscall.FILE_ATTRIBUTE_NORMAL) })

	if !dirWritable(dir) {
		t.Fatal("a folder carrying the read-only attribute was reported as not writable")
	}
	if err := os.WriteFile(filepath.Join(dir, "probe.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("the folder really is writable, yet a write failed: %v", err)
	}
}

func TestMissingPathAndPlainFileAreNotWritableFolders(t *testing.T) {
	dir := t.TempDir()
	if !dirWritable(dir) {
		t.Fatal("a fresh temp folder must be writable")
	}
	if dirWritable(filepath.Join(dir, "missing")) {
		t.Error("a missing path is not a writable folder")
	}
	file := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if dirWritable(file) {
		t.Error("a file is not a writable folder")
	}
}

func TestOnlyARefusalCountsAsNotWritable(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"access denied", syscall.Errno(5), true},
		{"write-protected media", syscall.Errno(19), true},
		{"denied by a file server", syscall.Errno(65), true},
		{"wrapped access denied", fmt.Errorf("open: %w", &os.PathError{Op: "open", Path: "x", Err: syscall.Errno(5)}), true},
		{"path too long for the call", syscall.Errno(206), false},
		{"folder in use", syscall.Errno(32), false},
		{"not an error number", errors.New("unknown"), false},
	}
	for _, tc := range cases {
		if got := refusesWrite(tc.err); got != tc.want {
			t.Errorf("%s: refusesWrite = %v, want %v", tc.name, got, tc.want)
		}
	}
}

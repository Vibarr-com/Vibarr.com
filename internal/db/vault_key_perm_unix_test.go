//go:build !windows

package db

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A key file Vibarr cannot make private (for example one owned by another account on a shared
// mount) must be reported instead of silently staying readable by everyone.
func TestKeyFileThatCannotBeMadePrivateIsReported(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	mgr, err := Open(mainPath, filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	sealed := mgr.EncryptSecret("indexers.api_key", "keep-me")
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	keyPath := filepath.Join(dir, vaultKeyFilename)
	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatal(err)
	}

	prevChmod := chmodKeyFile
	chmodKeyFile = func(string, os.FileMode) error { return os.ErrPermission }
	defer func() { chmodKeyFile = prevChmod }()

	for i := 0; i < 2; i++ {
		mgr, err = Open(mainPath, filepath.Join(dir, "activity.db"))
		if err != nil {
			t.Fatalf("reopen with a loose key file must still start: %v", err)
		}
		if got, derr := mgr.DecryptSecret("indexers.api_key", sealed); derr != nil || got != "keep-me" {
			t.Fatalf("saved secret must stay readable, got %q err=%v", got, derr)
		}
		if err := mgr.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
	if n := strings.Count(buf.String(), "can be read by other accounts"); n != 1 {
		t.Fatalf("want one warning naming the loose key file, got %d in:\n%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), keyPath) {
		t.Fatalf("warning must name the key file %s:\n%s", keyPath, buf.String())
	}
}

func TestKeyFileMadePrivateIsNotReported(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	mgr, err := Open(mainPath, filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	_ = mgr.Close()
	keyPath := filepath.Join(dir, vaultKeyFilename)
	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatal(err)
	}
	mgr, err = Open(mainPath, filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	_ = mgr.Close()
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("a loose key file Vibarr owns is made owner-only, got %v", info.Mode().Perm())
	}
	if strings.Contains(buf.String(), "can be read by other accounts") {
		t.Fatalf("no warning once the key file is private:\n%s", buf.String())
	}
}

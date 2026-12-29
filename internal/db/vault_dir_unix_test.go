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

func TestLooseSecretsDirWarningOnlyWhenOthersCanChangeTheFolder(t *testing.T) {
	cases := []struct {
		mode os.FileMode
		warn bool
	}{
		{0o700, false},
		{0o750, false},
		{0o755, false},
		{0o770, true},
		{0o775, true},
		{0o777, true},
		{0o777 | os.ModeSticky, false},
	}
	for _, c := range cases {
		dir := filepath.Join(t.TempDir(), "config")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, c.mode); err != nil {
			t.Fatal(err)
		}
		msg := looseSecretsDirWarning(dir)
		if c.warn && (!strings.Contains(msg, dir) || !strings.Contains(msg, "other accounts")) {
			t.Errorf("mode %v: want a warning naming %s, got %q", c.mode, dir, msg)
		}
		if !c.warn && msg != "" {
			t.Errorf("mode %v: want no warning, got %q", c.mode, msg)
		}
	}
	if msg := looseSecretsDirWarning(filepath.Join(t.TempDir(), "missing")); msg != "" {
		t.Errorf("a folder that does not exist yet must not warn, got %q", msg)
	}
}

func TestOpenWarnsOnceAboutAConfigFolderOthersCanChange(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	dir := filepath.Join(t.TempDir(), "config")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		mgr, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if err := mgr.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
	if n := strings.Count(buf.String(), "can be changed by other accounts"); n != 1 {
		t.Fatalf("want the loose-folder warning exactly once per process, got %d in:\n%s", n, buf.String())
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o777 {
		t.Fatalf("an existing folder keeps the permissions its owner chose, got %v", info.Mode().Perm())
	}
	keyInfo, err := os.Stat(filepath.Join(dir, vaultKeyFilename))
	if err != nil {
		t.Fatalf("vault key: %v", err)
	}
	if keyInfo.Mode().Perm() != 0o600 {
		t.Fatalf("vault key must be owner-only even in a loose folder, got %v", keyInfo.Mode().Perm())
	}
}

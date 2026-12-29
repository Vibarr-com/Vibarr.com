package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestResolveConfigDirSaysWhatToDoWhenAFileIsInTheWay(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{file, filepath.Join(file, "sub")} {
		_, err := ResolveConfigDir(dir)
		if err == nil {
			t.Fatalf("%s: no error", dir)
		}
		if msg := err.Error(); !strings.Contains(msg, "--config-dir") || !strings.Contains(msg, dir) {
			t.Fatalf("%s: error does not say what to do: %v", dir, err)
		}
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "x" {
		t.Fatalf("the file in the way was changed: %q, %v", data, err)
	}
}

func TestResolveConfigDirSaysWhatToDoWhenItCannotBeCreated(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder the test may not write to")
	}
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	dir := filepath.Join(parent, "vibarr")
	_, err := ResolveConfigDir(dir)
	if err == nil {
		t.Fatal("no error")
	}
	if msg := err.Error(); !strings.Contains(msg, "--config-dir") || !strings.Contains(msg, dir) {
		t.Fatalf("error does not say what to do: %v", err)
	}
}

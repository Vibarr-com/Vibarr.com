package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadRefusesAnUnusablePort(t *testing.T) {
	for _, v := range []string{"abc", "0", "-1", "70000", "9705x"} {
		t.Setenv("VIBARR_PORT", v)
		if _, err := Load("", 0, t.TempDir()); err == nil {
			t.Errorf("VIBARR_PORT=%q: start-up accepted it and would listen on another port", v)
		}
	}
	t.Setenv("VIBARR_PORT", "")
	if _, err := Load("", 70000, t.TempDir()); err == nil {
		t.Error("--port 70000 was accepted")
	}
	if _, err := Load("", -1, t.TempDir()); err == nil {
		t.Error("--port -1 was accepted")
	}
}

func TestLoadKeepsAValidPort(t *testing.T) {
	t.Setenv("VIBARR_PORT", " 8080 ")
	cfg, err := Load("", 0, t.TempDir())
	if err != nil || cfg.Port != 8080 {
		t.Fatalf("got port %v, err %v", cfg, err)
	}
	t.Setenv("VIBARR_PORT", "")
	cfg, err = Load("", 0, t.TempDir())
	if err != nil || cfg.Port != 9705 {
		t.Fatalf("default port: got %v, err %v", cfg, err)
	}
}

func TestIsWritableDirDoesNotClobberFixedProbeFile(t *testing.T) {
	dir := t.TempDir()
	sentinel := filepath.Join(dir, ".vibarr_write_probe")
	if err := os.WriteFile(sentinel, []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !isWritableDir(dir) {
		t.Fatalf("expected temp dir to be writable")
	}
	got, err := os.ReadFile(sentinel)
	if err != nil || string(got) != "keep-me" {
		t.Fatalf("sentinel file modified or removed: got %q, err %v", string(got), err)
	}
}

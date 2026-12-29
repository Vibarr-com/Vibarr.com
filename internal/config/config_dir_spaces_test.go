package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigDirIgnoresSpacesAroundTheValue(t *testing.T) {
	t.Chdir(t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("ProgramData", home)

	want := filepath.Join(t.TempDir(), "cfg")
	t.Setenv("VIBARR_CONFIG_DIR", " "+want+" \r\n")
	cfg, err := Load("", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConfigDir != want || !cfg.ConfigDirChosen {
		t.Fatalf("ConfigDir = %q chosen=%v, want %q chosen", cfg.ConfigDir, cfg.ConfigDirChosen, want)
	}

	got, err := ResolveConfigDir("  " + want + " ")
	if err != nil || got != want {
		t.Fatalf("ResolveConfigDir with spaces = %q, %v; want %q", got, err, want)
	}

	t.Setenv("VIBARR_CONFIG_DIR", "  ")
	cfg, err = Load("", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConfigDirChosen || strings.TrimSpace(filepath.Base(cfg.ConfigDir)) == "" {
		t.Fatalf("a blank VIBARR_CONFIG_DIR was used as a folder: %q chosen=%v", cfg.ConfigDir, cfg.ConfigDirChosen)
	}
}

package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The config directory holds the databases, the vault key, backups and logs. One that Vibarr
// creates is owner-only, and the backups folder is owner-only even when it already existed.
func TestCreatedConfigAndBackupDirectoriesAreOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes")
	}
	dir := filepath.Join(t.TempDir(), "fresh", "vibarr")
	abs, err := ResolveConfigDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(abs); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("new config directory has mode %v, want 0700 (%v)", info.Mode().Perm(), err)
	}
	backups := filepath.Join(abs, "backups")
	if err := os.Mkdir(backups, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(backups, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{ConfigDir: abs}
	if got := cfg.BackupsDir(); got != backups {
		t.Fatalf("BackupsDir = %q, want %q", got, backups)
	}
	if info, err := os.Stat(backups); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("backups directory has mode %v, want 0700 (%v)", info.Mode().Perm(), err)
	}
}

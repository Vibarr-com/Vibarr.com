package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The same folder reached under a different spelling (a case-insensitive disk) is still the same folder.
func TestMirrorTargetRejectsConfigFolderSpelledDifferently(t *testing.T) {
	_, configDir, backupsDir, _ := openMirrorTestDB(t)
	upperConfig := filepath.Join(filepath.Dir(configDir), "CONFIG")
	a, errA := os.Stat(configDir)
	b, errB := os.Stat(upperConfig)
	if errA != nil || errB != nil || !os.SameFile(a, b) {
		t.Skip("temp folder is on a case-sensitive disk")
	}
	if err := os.MkdirAll(filepath.Join(configDir, "offsite"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{
		upperConfig,
		filepath.Join(upperConfig, "BACKUPS"),
		filepath.Join(upperConfig, "offsite"),
		filepath.Join(upperConfig, "not_created_yet"),
	} {
		err := ValidateMirrorTarget(context.Background(), target, configDir, backupsDir, 2*time.Second)
		if !errors.Is(err, ErrMirrorTargetOverlap) {
			t.Errorf("ValidateMirrorTarget(%q) = %v, want overlap error", target, err)
		}
	}
}

// A hard-to-spot alias must not hide that the config folder sits inside the chosen target.
func TestMirrorTargetRejectsParentOfConfigSpelledDifferently(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "Data", "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "DATA")
	a, errA := os.Stat(filepath.Dir(configDir))
	b, errB := os.Stat(alias)
	if errA != nil || errB != nil || !os.SameFile(a, b) {
		t.Skip("temp folder is on a case-sensitive disk")
	}
	err := ValidateMirrorTarget(context.Background(), alias, configDir, "", 2*time.Second)
	if !errors.Is(err, ErrMirrorTargetOverlap) {
		t.Fatalf("ValidateMirrorTarget(%q) = %v, want overlap error", alias, err)
	}
}

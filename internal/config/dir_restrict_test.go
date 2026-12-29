package config

import (
	"errors"
	"path/filepath"
	"testing"
)

// A config directory Vibarr creates gets the owner-only permissions (an access list on Windows,
// where file modes do nothing); one that already exists keeps what its owner set.
func TestNewConfigDirectoryIsRestrictedOnlyWhenCreated(t *testing.T) {
	var restricted []string
	orig := restrictNewDir
	restrictNewDir = func(p string) error { restricted = append(restricted, p); return nil }
	t.Cleanup(func() { restrictNewDir = orig })

	dir := filepath.Join(t.TempDir(), "fresh", "vibarr")
	abs, err := ResolveConfigDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(restricted) != 1 || restricted[0] != abs {
		t.Fatalf("restricted %v after creating %q, want exactly that folder", restricted, abs)
	}

	restricted = nil
	if _, err := ResolveConfigDir(dir); err != nil {
		t.Fatal(err)
	}
	if len(restricted) != 0 {
		t.Fatalf("an existing config directory was restricted again: %v", restricted)
	}
}

func TestConfigDirectoryRestrictionFailureIsReported(t *testing.T) {
	orig := restrictNewDir
	restrictNewDir = func(string) error { return errors.New("access list refused") }
	t.Cleanup(func() { restrictNewDir = orig })

	if _, err := ResolveConfigDir(filepath.Join(t.TempDir(), "vibarr")); err == nil {
		t.Fatal("ResolveConfigDir succeeded although the new folder could not be made owner-only")
	}
}

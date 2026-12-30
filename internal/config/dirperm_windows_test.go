//go:build windows

package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNewFolderOnAnOrdinaryVolumeIsMadeOwnerOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vibarr")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if !volumeKeepsAccessLists(dir) {
		t.Skip("the temp folder is on a volume without access lists")
	}
	if err := restrictToOwner(dir); err != nil {
		t.Fatalf("restrictToOwner: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "probe.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("the owner can no longer write to the folder: %v", err)
	}
}

func TestVolumeThatCannotBeAskedCountsAsKeepingAccessLists(t *testing.T) {
	if !volumeKeepsAccessLists(`\\?\Volume{00000000-0000-0000-0000-000000000000}\vibarr`) {
		t.Fatal("an unknown volume must not be treated as one where restricting can be skipped")
	}
}

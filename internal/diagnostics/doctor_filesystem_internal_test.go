package diagnostics

import (
	"strings"
	"testing"
)

func TestCheckConfigFilesystemWarnsOnNetworkShareAndPassesOnLocalDisk(t *testing.T) {
	orig := networkFilesystemWarning
	t.Cleanup(func() { networkFilesystemWarning = orig })

	networkFilesystemWarning = func(string) string { return "" }
	if c := checkConfigFilesystem(t.TempDir()); c.Status != "ok" || c.Name != "Config Folder Filesystem" {
		t.Fatalf("local disk should pass: %+v", c)
	}

	networkFilesystemWarning = func(dir string) string {
		return "The config folder " + dir + " is on a network or FUSE filesystem (nfs)."
	}
	c := checkConfigFilesystem("/config")
	if c.Status != "warn" || !strings.Contains(c.Detail, "/config") || !strings.Contains(c.Detail, "nfs") {
		t.Fatalf("network share should warn and name the folder and filesystem: %+v", c)
	}
}

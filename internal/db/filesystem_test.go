package db

import (
	"strings"
	"testing"
)

func TestIsNetworkFilesystemFlagsSharesAndFUSEOnly(t *testing.T) {
	for _, name := range []string{"nfs", "NFS4", "smbfs", "cifs", "smb2", "afpfs", "webdav", "9p", "ceph", "fuse", "macfuse", "fuse.shfs", "fuseblk", "fusefs", "remote"} {
		if !isNetworkFilesystem(name) {
			t.Errorf("%q should be treated as unsafe for SQLite", name)
		}
	}
	for _, name := range []string{"apfs", "hfs", "ext4", "xfs", "btrfs", "zfs", "overlayfs", "tmpfs", "ntfs", "ntfs3", "exfat", "vfat", "msdos", "ufs", "f2fs", "bcachefs", "", "0x1234"} {
		if isNetworkFilesystem(name) {
			t.Errorf("%q is a local filesystem and must not raise a warning", name)
		}
	}
}

func TestLocalConfigFolderRaisesNoFilesystemWarning(t *testing.T) {
	dir := t.TempDir()
	fs := DetectFilesystem(dir)
	if fs.Network {
		t.Skipf("test temp dir is on %q", fs.Type)
	}
	if w := NetworkFilesystemWarning(dir); w != "" {
		t.Fatalf("local folder produced a warning: %s", w)
	}
	if fs := DetectFilesystem(dir + "/does-not-exist"); fs.Network {
		t.Fatalf("a missing path must not be reported as a network filesystem: %+v", fs)
	}
}

func TestNetworkFilesystemWarningIsPlainAndNamesFolderAndType(t *testing.T) {
	orig := filesystemTypeNameFn
	t.Cleanup(func() { filesystemTypeNameFn = orig })
	filesystemTypeNameFn = func(string) string { return "nfs" }

	w := NetworkFilesystemWarning("/config")
	for _, want := range []string{"/config", "nfs", "local disk"} {
		if !strings.Contains(w, want) {
			t.Errorf("warning %q should mention %q", w, want)
		}
	}
}

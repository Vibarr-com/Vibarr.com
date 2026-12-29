//go:build linux

package db

import (
	"fmt"
	"syscall"
)

// Filesystem magic numbers from statfs(2).
var linuxFilesystemNames = map[uint32]string{
	0x6969:     "nfs",
	0x517B:     "smb",
	0xFF534D42: "cifs",
	0xFE534D42: "smb2",
	0x65735546: "fuse",
	0x01021997: "9p",
	0x00C36400: "ceph",
	0xEF53:     "ext4",
	0x58465342: "xfs",
	0x9123683E: "btrfs",
	0x2FC12FC1: "zfs",
	0x794C7630: "overlayfs",
	0x01021994: "tmpfs",
	0x2011BAB0: "exfat",
	0x4D44:     "vfat",
	0xF2F52010: "f2fs",
	0xCA451A4E: "bcachefs",
}

func filesystemTypeName(path string) string {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return ""
	}
	magic := uint32(st.Type)
	if name, ok := linuxFilesystemNames[magic]; ok {
		return name
	}
	return fmt.Sprintf("0x%x", magic)
}

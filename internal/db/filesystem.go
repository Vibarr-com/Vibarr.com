package db

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// ErrUnsafeDatabaseFilesystem is returned when the config folder is mounted on a network or FUSE
// filesystem where SQLite locks and write ordering are unsafe, unless VIBARR_ALLOW_UNSAFE_DB_FS=1.
var ErrUnsafeDatabaseFilesystem = errors.New("config folder is on an unsupported network or FUSE filesystem")

const AllowUnsafeDBFilesystemEnv = "VIBARR_ALLOW_UNSAFE_DB_FS"

func allowUnsafeEnv(key string) bool {
	v := strings.TrimSpace(os.Getenv(key))
	return v == "1" || strings.EqualFold(v, "true")
}

// CheckDatabaseFilesystem enforces local filesystem storage for SQLite databases by default.
func CheckDatabaseFilesystem(configDir string) error {
	w := NetworkFilesystemWarning(configDir)
	if w == "" || allowUnsafeEnv(AllowUnsafeDBFilesystemEnv) {
		return nil
	}
	return fmt.Errorf("%w: %s (set %s=1 only if you understand the corruption risk)", ErrUnsafeDatabaseFilesystem, w, AllowUnsafeDBFilesystemEnv)
}

// FilesystemInfo describes the filesystem a path lives on.
type FilesystemInfo struct {
	// Type is the filesystem name ("apfs", "ext4", "nfs", ...) or "" when it could not be determined.
	Type string `json:"type"`
	// Network is true for filesystems whose file locking and write ordering SQLite cannot rely on:
	// network shares and user-space (FUSE) mounts.
	Network bool `json:"network"`
}

// DetectFilesystem reports the filesystem holding path. It never fails: an unknown filesystem comes back
// with an empty Type and Network false.
func DetectFilesystem(path string) FilesystemInfo {
	name := filesystemTypeNameFn(path)
	return FilesystemInfo{Type: name, Network: isNetworkFilesystem(name)}
}

// NetworkFilesystemWarning is the plain-English explanation shown when the config folder is on a
// filesystem SQLite is not safe on. It returns "" for local filesystems.
func NetworkFilesystemWarning(configDir string) string {
	fs := DetectFilesystem(configDir)
	if !fs.Network {
		return ""
	}
	return "The config folder " + configDir + " is on a network or FUSE filesystem (" + fs.Type + "). " +
		"SQLite databases can be corrupted there when the connection drops or file locks are lost. " +
		"Move the config folder to a local disk; media and download folders can stay on the share."
}

// filesystemTypeNameFn is the per-OS probe; tests replace it to stand in for a network mount.
var filesystemTypeNameFn = filesystemTypeName

func isNetworkFilesystem(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	switch n {
	case "nfs", "nfs4", "smb", "smbfs", "smb2", "cifs", "afpfs", "webdav", "9p", "ceph", "remote":
		return true
	}
	return strings.Contains(n, "fuse")
}

//go:build unix

package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// restoreConfigDirOwnership preserves a non-root config directory's owner when an offline restore
// runs as root (for example under sudo), so the service user can still open the restored files.
func restoreConfigDirOwnership(configDir string, stderr io.Writer) {
	restoreConfigDirOwnershipWith(configDir, stderr, os.Geteuid, os.Lchown)
}

func restoreConfigDirOwnershipWith(configDir string, stderr io.Writer, geteuid func() int, lchown func(string, int, int) error) {
	if geteuid() != 0 {
		return
	}
	info, err := os.Stat(configDir)
	if err != nil {
		return
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || (st.Uid == 0 && st.Gid == 0) {
		return
	}
	restoreDirOwnership(configDir, int(st.Uid), int(st.Gid), stderr, lchown)
}

func restoreDirOwnership(configDir string, wantUID, wantGID int, stderr io.Writer, lchown func(string, int, int) error) {
	_ = filepath.WalkDir(configDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			fmt.Fprintf(stderr, "warning: could not inspect %s for ownership restore: %v\n", path, walkErr)
			return nil
		}
		if path == configDir {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			fmt.Fprintf(stderr, "warning: could not stat %s for ownership restore: %v\n", path, err)
			return nil
		}
		fst, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || (int(fst.Uid) == wantUID && int(fst.Gid) == wantGID) {
			return nil
		}
		if err := lchown(path, wantUID, wantGID); err != nil {
			fmt.Fprintf(stderr, "warning: could not restore ownership on %s: %v\n", path, err)
		}
		return nil
	})
}

//go:build unix

package library

import (
	"fmt"
	"path/filepath"
	"syscall"
)

func probeRootMountDevID(dir string) (devID string, distinctFromParent bool, err error) {
	var st syscall.Stat_t
	if err := syscall.Stat(dir, &st); err != nil {
		return "", false, err
	}
	devID = fmt.Sprintf("%d", st.Dev)
	parent := filepath.Dir(filepath.Clean(dir))
	if parent != "" && parent != filepath.Clean(dir) {
		var pst syscall.Stat_t
		if perr := syscall.Stat(parent, &pst); perr == nil && pst.Dev != st.Dev {
			distinctFromParent = true
		}
	}
	return devID, distinctFromParent, nil
}

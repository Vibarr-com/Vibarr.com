//go:build !windows

package cleanup

import (
	"os"
	"syscall"
)

func reclaimedBytesForStat(fi os.FileInfo) int64 {
	if fi == nil {
		return 0
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st != nil && st.Nlink > 1 {
		// Hardlinked file (e.g. still seeding): unlinking frees 0 disk bytes.
		return 0
	}
	return fi.Size()
}

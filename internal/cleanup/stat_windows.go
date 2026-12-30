//go:build windows

package cleanup

import "os"

func reclaimedBytesForStat(fi os.FileInfo) int64 {
	if fi == nil {
		return 0
	}
	return fi.Size()
}

//go:build !windows

package diagnostics

import (
	"errors"
	"syscall"
)

const bytesPerGiB = 1024 * 1024 * 1024

// blocksToBytes turns a block count into bytes. Some systems report a negative count of available
// blocks when only the reserve kept for the administrator is left: that is an empty volume, not a
// huge one.
func blocksToBytes(blocks, blockSize int64) uint64 {
	if blocks <= 0 || blockSize <= 0 {
		return 0
	}
	if uint64(blocks) > ^uint64(0)/uint64(blockSize) {
		return ^uint64(0)
	}
	return uint64(blocks) * uint64(blockSize)
}

func statVolume(path string) (available, total uint64, err error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, 0, err
	}
	if stat.Bsize <= 0 {
		return 0, 0, errors.New("filesystem reported invalid block size")
	}
	return blocksToBytes(int64(stat.Bavail), int64(stat.Bsize)), blocksToBytes(int64(stat.Blocks), int64(stat.Bsize)), nil
}

func freeSpaceGB(path string) (float64, error) {
	available, _, err := statVolume(path)
	if err != nil {
		return 0, err
	}
	return float64(available) / bytesPerGiB, nil
}

func totalSpaceGB(path string) (float64, error) {
	_, total, err := statVolume(path)
	if err != nil {
		return 0, err
	}
	return float64(total) / bytesPerGiB, nil
}

func freeBytes(path string) (uint64, error) {
	available, _, err := statVolume(path)
	return available, err
}

func dirWritable(path string) bool {
	// W_OK = 2; access(2) honours the effective uid/gid, ACL-free mounts and read-only filesystems.
	return syscall.Access(path, 2) == nil
}

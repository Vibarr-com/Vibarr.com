//go:build !windows

package db

import (
	"errors"
	"os"
	"syscall"
)

// openExclusiveLockFile opens path and takes a non-blocking exclusive flock on it.
// held is true only when another open file description already holds the lock.
func openExclusiveLockFile(path string) (f *os.File, held bool, err error) {
	f, err = os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, true, nil
		}
		return nil, false, err
	}
	return f, false, nil
}

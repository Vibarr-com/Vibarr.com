//go:build windows

package db

import (
	"errors"
	"os"
	"syscall"
)

// openExclusiveLockFile opens path without write sharing, so a second process that tries to open it
// for writing fails with a sharing violation while the first one is alive. Read sharing stays on so
// the second process can read the owner's PID.
func openExclusiveLockFile(path string) (f *os.File, held bool, err error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, false, err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, syscall.FILE_SHARE_READ, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		const errorSharingViolation = syscall.Errno(32)
		if errors.Is(err, errorSharingViolation) {
			return nil, true, nil
		}
		return nil, false, err
	}
	return os.NewFile(uintptr(h), path), false, nil
}

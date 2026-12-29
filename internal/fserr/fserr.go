// Package fserr classifies filesystem errors the same way on every operating system.
//
// The portable error numbers in package syscall (ENOSPC, EXDEV and so on) are only ever
// returned by Unix kernels. Windows reports its own system error codes, which never compare
// equal to them, so code that checks the Unix numbers directly silently misses the condition
// there.
package fserr

import (
	"errors"
	"syscall"
)

// Windows system error codes. They live in a file built on every platform so the tables are
// covered by tests wherever the suite runs.
var (
	windowsDiskFull    = []syscall.Errno{39, 112} // ERROR_HANDLE_DISK_FULL, ERROR_DISK_FULL
	windowsCrossDevice = []syscall.Errno{17}      // ERROR_NOT_SAME_DEVICE
	windowsReadOnly    = []syscall.Errno{19}      // ERROR_WRITE_PROTECT
	windowsUnsupported = []syscall.Errno{1, 50}   // ERROR_INVALID_FUNCTION, ERROR_NOT_SUPPORTED
)

// IsDiskFull reports whether err means the volume (or the user's quota on it) has no room left.
func IsDiskFull(err error) bool { return hasErrno(err, diskFullCodes) }

// IsCrossDevice reports whether err means a link or rename was refused because the two paths
// are on different volumes.
func IsCrossDevice(err error) bool { return hasErrno(err, crossDeviceCodes) }

// IsReadOnly reports whether err means the volume is mounted read-only or write-protected.
func IsReadOnly(err error) bool { return hasErrno(err, readOnlyCodes) }

// IsUnsupported reports whether err means the filesystem does not offer the operation at all,
// for example hardlinks on exFAT.
func IsUnsupported(err error) bool { return hasErrno(err, unsupportedCodes) }

func hasErrno(err error, codes []syscall.Errno) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	for _, c := range codes {
		if errno == c {
			return true
		}
	}
	return false
}

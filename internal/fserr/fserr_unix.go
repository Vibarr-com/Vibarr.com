//go:build unix

package fserr

import "syscall"

var (
	diskFullCodes    = []syscall.Errno{syscall.ENOSPC, syscall.EDQUOT}
	crossDeviceCodes = []syscall.Errno{syscall.EXDEV}
	readOnlyCodes    = []syscall.Errno{syscall.EROFS}
	unsupportedCodes = []syscall.Errno{syscall.ENOTSUP, syscall.EOPNOTSUPP}
	inUseCodes       = []syscall.Errno{syscall.EBUSY, syscall.ETXTBSY}
)

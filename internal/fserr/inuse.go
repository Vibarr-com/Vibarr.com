package fserr

import "syscall"

// ERROR_SHARING_VIOLATION, ERROR_LOCK_VIOLATION
var windowsInUse = []syscall.Errno{32, 33}

// IsInUse reports whether err means another program has the file open in a way that blocks the
// operation: a virus scanner or indexer reading a new file on Windows, or a client holding a file
// open on a network share. It clears by itself once that program lets go.
func IsInUse(err error) bool { return hasErrno(err, inUseCodes) }

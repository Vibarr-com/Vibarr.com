//go:build unix

package fserr

import (
	"os"
	"syscall"
	"testing"
)

func TestUnixErrorsAreClassified(t *testing.T) {
	if !IsDiskFull(&os.PathError{Op: "write", Path: "a", Err: syscall.ENOSPC}) {
		t.Error("ENOSPC is a full disk")
	}
	if !IsDiskFull(&os.PathError{Op: "write", Path: "a", Err: syscall.EDQUOT}) {
		t.Error("an exhausted quota is a full disk")
	}
	if !IsCrossDevice(&os.LinkError{Op: "link", Old: "a", New: "b", Err: syscall.EXDEV}) {
		t.Error("EXDEV is a cross-volume link")
	}
	if !IsReadOnly(&os.PathError{Op: "open", Path: "a", Err: syscall.EROFS}) {
		t.Error("EROFS is a read-only volume")
	}
	if !IsUnsupported(&os.LinkError{Op: "link", Old: "a", New: "b", Err: syscall.ENOTSUP}) {
		t.Error("ENOTSUP is an unsupported operation")
	}
	if !IsInUse(&os.LinkError{Op: "rename", Old: "a", New: "b", Err: syscall.EBUSY}) {
		t.Error("EBUSY is a file in use")
	}
	if !IsInUse(&os.PathError{Op: "open", Path: "a", Err: syscall.ETXTBSY}) {
		t.Error("ETXTBSY is a file in use")
	}
	if IsInUse(&os.PathError{Op: "open", Path: "a", Err: syscall.EACCES}) {
		t.Error("EACCES is not a file in use")
	}
	if IsDiskFull(&os.PathError{Op: "write", Path: "a", Err: syscall.EACCES}) {
		t.Error("EACCES is not a full disk")
	}
}

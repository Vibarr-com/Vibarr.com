package fserr

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"testing"
)

func TestWindowsCodesAreRecognisedThroughWrappedErrors(t *testing.T) {
	cases := []struct {
		name  string
		code  syscall.Errno
		table []syscall.Errno
	}{
		{"disk full", 112, windowsDiskFull},
		{"disk full on an open handle", 39, windowsDiskFull},
		{"link across volumes", 17, windowsCrossDevice},
		{"write protected", 19, windowsReadOnly},
		{"hardlinks not offered", 1, windowsUnsupported},
	}
	for _, tc := range cases {
		wrapped := fmt.Errorf("copy: %w", &os.LinkError{Op: "link", Old: "a", New: "b", Err: tc.code})
		if !hasErrno(wrapped, tc.table) {
			t.Errorf("%s: code %d not recognised", tc.name, tc.code)
		}
	}
	if hasErrno(&os.PathError{Op: "write", Path: "a", Err: syscall.Errno(5)}, windowsDiskFull) {
		t.Error("access denied must not be reported as a full disk")
	}
}

func TestPlainErrorsAreNeverClassified(t *testing.T) {
	for _, err := range []error{nil, errors.New("no space left on device"), os.ErrPermission} {
		if IsDiskFull(err) || IsCrossDevice(err) || IsReadOnly(err) || IsUnsupported(err) {
			t.Errorf("%v must not be classified", err)
		}
	}
}

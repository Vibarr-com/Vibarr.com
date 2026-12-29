package fserr

import (
	"fmt"
	"os"
	"syscall"
	"testing"
)

func TestWindowsFileInUseCodesAreRecognisedThroughWrappedErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"file open in another program", &os.LinkError{Op: "rename", Old: "a", New: "b", Err: syscall.Errno(32)}, true},
		{"part of the file is locked", &os.PathError{Op: "read", Path: "a", Err: syscall.Errno(33)}, true},
		{"wrapped twice", fmt.Errorf("place: %w", &os.PathError{Op: "open", Path: "a", Err: syscall.Errno(32)}), true},
		{"access denied", &os.PathError{Op: "open", Path: "a", Err: syscall.Errno(5)}, false},
		{"file not found", &os.PathError{Op: "open", Path: "a", Err: syscall.Errno(2)}, false},
		{"disk full", &os.PathError{Op: "write", Path: "a", Err: syscall.Errno(112)}, false},
		{"no error", nil, false},
	}
	for _, tc := range cases {
		if got := hasErrno(tc.err, windowsInUse); got != tc.want {
			t.Errorf("%s: in use = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestFileInUseIsItsOwnClass(t *testing.T) {
	for _, code := range inUseCodes {
		err := &os.PathError{Op: "rename", Path: "a", Err: code}
		if !IsInUse(err) {
			t.Errorf("code %d is not reported as in use", code)
		}
		if IsDiskFull(err) || IsCrossDevice(err) || IsReadOnly(err) || IsUnsupported(err) {
			t.Errorf("code %d is also reported as another class", code)
		}
	}
	if IsInUse(os.ErrPermission) || IsInUse(nil) {
		t.Error("a plain permission error or no error is not a file in use")
	}
}

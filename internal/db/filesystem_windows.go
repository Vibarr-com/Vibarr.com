//go:build windows

package db

import (
	"path/filepath"
	"syscall"
	"unsafe"
)

// driveRemote is the GetDriveType result for a mapped network drive or UNC path.
const driveRemote = 4

func filesystemTypeName(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	// A local folder that is a link or junction to a share is on that share.
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	root := filepath.VolumeName(abs) + `\`
	p, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return ""
	}
	kind, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetDriveTypeW").Call(uintptr(unsafe.Pointer(p)))
	if kind == driveRemote {
		return "remote"
	}
	return ""
}

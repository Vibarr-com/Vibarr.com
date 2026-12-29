//go:build windows

package diagnostics

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

var (
	modKernel32             = syscall.NewLazyDLL("kernel32.dll")
	procGetDiskFreeSpaceExW = modKernel32.NewProc("GetDiskFreeSpaceExW")
)

func queryDiskSpaceEx(path string) (freeBytesAvailable, totalBytes uint64, err error) {
	if err = procGetDiskFreeSpaceExW.Find(); err != nil {
		return 0, 0, err
	}
	ptr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	var totalFreeBytes uint64
	r1, _, e1 := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(unsafe.Pointer(&freeBytesAvailable)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFreeBytes)),
	)
	if r1 == 0 {
		return 0, 0, e1
	}
	return freeBytesAvailable, totalBytes, nil
}

func freeSpaceGB(path string) (float64, error) {
	freeAvail, _, err := queryDiskSpaceEx(path)
	if err != nil {
		return 0, err
	}
	return float64(freeAvail) / (1024 * 1024 * 1024), nil
}

func totalSpaceGB(path string) (float64, error) {
	_, total, err := queryDiskSpaceEx(path)
	if err != nil {
		return 0, err
	}
	return float64(total) / (1024 * 1024 * 1024), nil
}

func freeBytes(path string) (uint64, error) {
	freeAvail, _, err := queryDiskSpaceEx(path)
	if err != nil {
		return 0, err
	}
	return freeAvail, nil
}

// fileAddEntries is the right to create files and folders inside a folder.
const fileAddEntries = 0x0002 | 0x0004

// dirWritable asks Windows whether this account may create files and folders in the folder, without creating
// anything. The read-only attribute is not used: on a folder it does not stop writing, and Windows
// sets it on ordinary folders such as Videos and Music.
func dirWritable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	h, err := syscall.CreateFile(p, fileAddEntries,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil,
		syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return !refusesWrite(err)
	}
	_ = syscall.CloseHandle(h)
	return true
}

// refusesWrite reports whether err is Windows saying no to writing (access denied, write-protected
// media, access denied by a file server). Any other failure to open the folder, such as a path too
// long for this call, leaves the answer to the write itself.
func refusesWrite(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	switch errno {
	case 5, 19, 65:
		return true
	}
	return false
}

//go:build !windows

package db

import "syscall"

func setUmaskForTest(mask int) int { return syscall.Umask(mask) }

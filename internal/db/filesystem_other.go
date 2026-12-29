//go:build !linux && !darwin && !freebsd && !windows

package db

func filesystemTypeName(string) string { return "" }

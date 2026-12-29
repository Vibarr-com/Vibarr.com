//go:build darwin || freebsd

package db

import "syscall"

func filesystemTypeName(path string) string {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return ""
	}
	return cString(st.Fstypename[:])
}

// cString reads a NUL-terminated name out of a fixed-size kernel field.
func cString[T int8 | uint8](field []T) string {
	name := make([]byte, 0, len(field))
	for _, c := range field {
		if c == 0 {
			break
		}
		name = append(name, byte(c))
	}
	return string(name)
}

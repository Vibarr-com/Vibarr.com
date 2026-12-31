package library

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"
)

// TrashDirName is the recycle bin folder kept inside every library folder.
const TrashDirName = ".vibarr-trash"

const maxRelPathBytes = 1024

var caseInsensitivePaths = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

// CleanRelPath normalizes a library-relative path (forward slashes, no leading slash) and rejects
// anything that could leave its folder or name an internal file: traversal, absolute and drive
// paths, control characters, invalid UTF-8, and the recycle bin.
func CleanRelPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" || len(p) > maxRelPathBytes || !utf8.ValidString(p) {
		return "", ErrInvalidRelPath
	}
	for _, r := range p {
		if r == 0 || unicode.IsControl(r) {
			return "", ErrInvalidRelPath
		}
	}
	p = strings.ReplaceAll(p, "\\", "/")
	if strings.HasPrefix(p, "//") || hasDrivePrefix(p) {
		return "", ErrInvalidRelPath
	}
	p = strings.TrimLeft(p, "/")
	if p == "" {
		return "", ErrInvalidRelPath
	}
	for _, seg := range strings.Split(p, "/") {
		switch {
		case seg == "" || seg == "." || seg == "..":
			return "", ErrInvalidRelPath
		case strings.EqualFold(seg, TrashDirName):
			return "", ErrInvalidRelPath
		case runtime.GOOS == "windows" && (strings.ContainsRune(seg, ':') || isWindowsDeviceName(seg)):
			return "", ErrInvalidRelPath
		}
	}
	return p, nil
}

func hasDrivePrefix(p string) bool {
	return len(p) >= 2 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z'))
}

func isWindowsDeviceName(seg string) bool {
	base := strings.ToUpper(strings.TrimRight(seg, ". "))
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9' {
		return true
	}
	return false
}

// ResolveIn joins rel onto rootPath and proves the result stays inside the folder, following
// symlinks on the target or, when it does not exist yet, on its nearest existing ancestor.
// It never creates anything.
func ResolveIn(rootPath, rel string) (string, error) {
	clean, err := CleanRelPath(rel)
	if err != nil {
		return "", err
	}
	realRoot, err := realDir(rootPath)
	if err != nil {
		return "", err
	}
	full := filepath.Join(realRoot, filepath.FromSlash(clean))
	if !within(realRoot, full) {
		return "", ErrInvalidRelPath
	}
	probe := full
	for {
		resolved, err := filepath.EvalSymlinks(probe)
		if err == nil {
			if !within(realRoot, resolved) {
				return "", fmt.Errorf("%w: a link inside the folder points outside it", ErrInvalidRelPath)
			}
			if probe == full {
				return resolved, nil
			}
			return full, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if fi, lerr := os.Lstat(probe); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: dangling symlink is not allowed", ErrInvalidRelPath)
		}
		parent := filepath.Dir(probe)
		if parent == probe || !within(realRoot, parent) {
			return "", ErrInvalidRelPath
		}
		probe = parent
	}
}

// realDir returns the absolute, symlink-free form of an existing directory.
func realDir(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", ErrRootNotFound
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("library folder is not reachable: %w", err)
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", fmt.Errorf("library folder is not reachable: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: not a directory", ErrRootInvalid)
	}
	return real, nil
}

// within reports whether target equals root or lies below it, comparing whole path components.
func within(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if caseInsensitivePaths {
		rel2, err2 := filepath.Rel(strings.ToLower(root), strings.ToLower(target))
		if err2 == nil {
			rel = rel2
		}
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// overlaps reports whether a and b are the same folder or one contains the other.
func overlaps(a, b string) bool {
	return within(a, b) || within(b, a)
}

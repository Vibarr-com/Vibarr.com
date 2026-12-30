package library

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
)

const maxRootPathBytes = 4096

// Folders that hold the operating system or every user's home; a library folder may never be one
// of these or sit inside the subtree ones.
var (
	blockedExact = []string{
		"/home", "/Users", "/Volumes", "/mnt", "/media", "/srv", "/opt", "/var", "/private", "/private/var",
		"/tmp", "/private/tmp", "/root", "/data", "/config",
	}
	blockedTree = []string{
		"/proc", "/sys", "/dev", "/etc", "/boot", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/usr",
		"/run", "/System", "/Library", "/Applications", "/private/etc", "/cores",
	}
	blockedWindowsTree = []string{`\Windows`, `\Program Files`, `\Program Files (x86)`, `\ProgramData`}
)

// checkRootPath validates an owner-supplied folder and returns its cleaned form and its real,
// symlink-free location. The folder must already exist; it is never created here.
func checkRootPath(raw string) (clean, real string, err error) {
	p := strings.TrimSpace(raw)
	if p == "" || len(p) > maxRootPathBytes {
		return "", "", fmt.Errorf("%w: enter the full path of an existing folder", ErrRootInvalid)
	}
	for _, r := range p {
		if r == 0 || unicode.IsControl(r) {
			return "", "", fmt.Errorf("%w: the path contains control characters", ErrRootInvalid)
		}
	}
	if runtime.GOOS == "windows" && (strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) || strings.HasPrefix(p, `//?/`) || strings.HasPrefix(p, `//./`)) {
		return "", "", fmt.Errorf("%w: device paths are not allowed", ErrRootInvalid)
	}
	if !filepath.IsAbs(p) {
		return "", "", fmt.Errorf("%w: the path must be absolute (for example /data/media2)", ErrRootInvalid)
	}
	clean = filepath.Clean(p)
	info, statErr := os.Stat(clean)
	if statErr != nil {
		return "", "", fmt.Errorf("%w: the folder does not exist or cannot be opened", ErrRootInvalid)
	}
	if !info.IsDir() {
		return "", "", fmt.Errorf("%w: the path is a file, not a folder", ErrRootInvalid)
	}
	real, err = realDir(clean)
	if err != nil {
		return "", "", fmt.Errorf("%w: the folder cannot be opened", ErrRootInvalid)
	}
	if reason := blockedReason(clean, real); reason != "" {
		return "", "", fmt.Errorf("%w: %s", ErrRootInvalid, reason)
	}
	return clean, real, nil
}

func checkSettingsPath(raw string) (clean, real string, err error) {
	p := strings.TrimSpace(raw)
	if p == "" || len(p) > maxRootPathBytes {
		return "", "", fmt.Errorf("%w: enter an absolute folder path", ErrRootInvalid)
	}
	for _, r := range p {
		if r == 0 || unicode.IsControl(r) {
			return "", "", fmt.Errorf("%w: the path contains control characters", ErrRootInvalid)
		}
	}
	if runtime.GOOS == "windows" && (strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) || strings.HasPrefix(p, `//?/`) || strings.HasPrefix(p, `//./`)) {
		return "", "", fmt.Errorf("%w: device paths are not allowed", ErrRootInvalid)
	}
	if !filepath.IsAbs(p) {
		return "", "", fmt.Errorf("%w: the path must be absolute (for example /data/media)", ErrRootInvalid)
	}
	clean = filepath.Clean(p)
	real = realOrClean(clean)
	if reason := settingsPathBlockedReason(clean, real); reason != "" {
		return "", "", fmt.Errorf("%w: %s", ErrRootInvalid, reason)
	}
	return clean, real, nil
}

func settingsPathBlockedReason(paths ...string) string {
	for _, p := range paths {
		if filepath.Dir(p) == p {
			return "a whole drive or the filesystem root cannot be used"
		}
		if runtime.GOOS == "windows" {
			vol := filepath.VolumeName(p)
			for _, b := range blockedWindowsTree {
				if within(vol+b, p) {
					return "system folders cannot be used"
				}
			}
			continue
		}
		for _, b := range blockedTree {
			if within(b, p) {
				return "system folders cannot be used"
			}
		}
	}
	return ""
}

func blockedReason(paths ...string) string {
	home := ""
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		if rh, err := filepath.EvalSymlinks(h); err == nil {
			home = rh
		} else {
			home = filepath.Clean(h)
		}
	}
	for _, p := range paths {
		if filepath.Dir(p) == p {
			return "a whole drive or the filesystem root cannot be a library folder"
		}
		if home != "" && samePath(p, home) {
			return "your home folder itself cannot be a library folder; pick a folder inside it"
		}
		if runtime.GOOS == "windows" {
			vol := filepath.VolumeName(p)
			for _, b := range blockedWindowsTree {
				if within(vol+b, p) {
					return "system folders cannot be library folders"
				}
			}
			continue
		}
		for _, b := range blockedExact {
			if samePath(p, b) {
				return "this top-level folder holds other data; pick a folder inside it"
			}
		}
		for _, b := range blockedTree {
			if within(b, p) {
				return "system folders cannot be library folders"
			}
		}
	}
	return ""
}

func samePath(a, b string) bool {
	if caseInsensitivePaths {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// realOrClean returns the symlink-free form of p when it exists, or resolves symlinks on its
// nearest existing ancestor and re-appends the remaining path segments when p does not exist yet.
func realOrClean(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if realParent, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, realParent)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Join(parts...)
		}
	}
}

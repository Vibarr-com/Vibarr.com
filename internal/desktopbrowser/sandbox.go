package desktopbrowser

import (
	"os"
	"runtime"
	"strings"
)

// needsNoSandbox reports whether Chromium requires --no-sandbox on this host.
// macOS and Windows always use their native OS sandboxes; Linux keeps the sandbox
// enabled unless running as root, inside a container, or with user namespaces disabled.
func needsNoSandbox() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if os.Geteuid() == 0 {
		return true
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		return true
	}
	if raw, err := os.ReadFile("/proc/sys/kernel/unprivileged_userns_clone"); err == nil {
		if strings.TrimSpace(string(raw)) == "0" {
			return true
		}
	}
	if raw, err := os.ReadFile("/proc/sys/user/max_user_namespaces"); err == nil {
		if strings.TrimSpace(string(raw)) == "0" {
			return true
		}
	}
	return false
}

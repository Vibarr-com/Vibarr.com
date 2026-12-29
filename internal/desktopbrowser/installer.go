package desktopbrowser

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	cftVersionsURL    = "https://googlechromelabs.github.io/chrome-for-testing/last-known-good-versions-with-downloads.json"
	maxDownloadBytes  = 450 << 20 // 450 MiB hard cap
	maxExtractedBytes = 900 << 20 // 900 MiB zip-bomb guard
)

// InstallStatus describes the live state of an on-demand Chromium install.
type InstallStatus struct {
	State      string `json:"state"` // idle | downloading | extracting | ready | error
	Percent    int    `json:"percent"`
	Detail     string `json:"detail,omitempty"`
	Version    string `json:"version,omitempty"`
	BinaryPath string `json:"binary_path,omitempty"`
	Source     string `json:"source,omitempty"` // managed | system | none
	Supported  bool   `json:"supported"`
}

func cftPlatform() string {
	switch runtime.GOOS {
	case "linux":
		if runtime.GOARCH == "amd64" {
			return "linux64"
		}
	case "darwin":
		if runtime.GOARCH == "arm64" {
			return "mac-arm64"
		}
		if runtime.GOARCH == "amd64" {
			return "mac-x64"
		}
	case "windows":
		if runtime.GOARCH == "amd64" {
			return "win64"
		}
	}
	return ""
}

func managedBinaryCandidates(runtimeDir string) []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{
			filepath.Join(runtimeDir, "chrome-mac-arm64", "Google Chrome for Testing.app", "Contents", "MacOS", "Google Chrome for Testing"),
			filepath.Join(runtimeDir, "chrome-mac-x64", "Google Chrome for Testing.app", "Contents", "MacOS", "Google Chrome for Testing"),
		}
	case "windows":
		return []string{filepath.Join(runtimeDir, "chrome-win64", "chrome.exe")}
	default:
		return []string{
			filepath.Join(runtimeDir, "chrome-linux64", "chrome"),
			filepath.Join(runtimeDir, "chrome-headless-shell-linux64", "chrome-headless-shell"),
		}
	}
}

func systemBinaryCandidates() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
		}
	case "windows":
		return []string{
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
		}
	default:
		return []string{
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
			"/usr/bin/google-chrome",
			"/usr/bin/google-chrome-stable",
		}
	}
}

// FindBrowserBinary locates a managed on-demand Chromium install first, then any system Chromium/Chrome.
func FindBrowserBinary(baseDir string) (binPath, source string) {
	if baseDir != "" {
		rtDir := filepath.Join(baseDir, "runtime")
		for _, p := range managedBinaryCandidates(rtDir) {
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p, "managed"
			}
		}
	}
	for _, p := range systemBinaryCandidates() {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, "system"
		}
	}
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome"} {
		if p, err := exec.LookPath(name); err == nil && p != "" {
			return p, "system"
		}
	}
	return "", "none"
}

type cftManifest struct {
	Channels struct {
		Stable struct {
			Version   string `json:"version"`
			Downloads struct {
				Chrome []struct {
					Platform string `json:"platform"`
					URL      string `json:"url"`
				} `json:"chrome"`
			} `json:"downloads"`
		} `json:"Stable"`
	} `json:"channels"`
}

func isOfficialDownloadURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	return host == "storage.googleapis.com" && strings.HasPrefix(u.Path, "/chrome-for-testing-public/")
}

func fetchDownloadURL(ctx context.Context, platform string) (version, dlURL string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cftVersionsURL, nil)
	if err != nil {
		return "", "", err
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("browser catalog HTTP %d", resp.StatusCode)
	}
	var m cftManifest
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&m); err != nil {
		return "", "", err
	}
	for _, d := range m.Channels.Stable.Downloads.Chrome {
		if d.Platform == platform && isOfficialDownloadURL(d.URL) {
			return m.Channels.Stable.Version, d.URL, nil
		}
	}
	return "", "", fmt.Errorf("no portable Chromium build available for %s", platform)
}

func isWithinRoot(path, realRoot string) bool {
	cleanRoot := filepath.Clean(realRoot)
	cleanPath := filepath.Clean(path)
	if cleanPath == cleanRoot {
		return true
	}
	return strings.HasPrefix(cleanPath, cleanRoot+string(os.PathSeparator))
}

// ensureRealParentInsideRoot creates parent directories one component at a time without crossing
// any symlink that escapes realRoot, and verifies the final real parent stays inside realRoot.
func ensureRealParentInsideRoot(dstDir, relPath, realRoot string) (string, error) {
	relDir := filepath.Dir(relPath)
	cur := dstDir
	if relDir != "." && relDir != "" {
		for _, part := range strings.Split(relDir, string(os.PathSeparator)) {
			if part == "" || part == "." {
				continue
			}
			next := filepath.Join(cur, part)
			if fi, err := os.Lstat(next); err == nil {
				if fi.Mode()&os.ModeSymlink != 0 {
					return "", fmt.Errorf("archive entry traverses symlink directory %q", relPath)
				}
				if !fi.IsDir() {
					return "", fmt.Errorf("archive parent %q is not a directory", relPath)
				}
			} else if errors.Is(err, os.ErrNotExist) {
				if err := os.Mkdir(next, 0o755); err != nil {
					return "", err
				}
			} else {
				return "", err
			}
			cur = next
		}
	}
	realParent, err := filepath.EvalSymlinks(cur)
	if err != nil {
		return "", err
	}
	if !isWithinRoot(realParent, realRoot) {
		return "", fmt.Errorf("archive parent escapes destination: %q", relPath)
	}
	return realParent, nil
}

// extractZipSafe extracts zipPath strictly inside dstDir, rejecting zip-slip traversal,
// symlink-chain escapes, and oversized payloads.
func extractZipSafe(zipPath, dstDir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	realRoot, err := filepath.EvalSymlinks(dstDir)
	if err != nil {
		return err
	}
	cleanDst := filepath.Clean(dstDir) + string(os.PathSeparator)
	var totalBytes int64
	for _, f := range zr.File {
		name := filepath.FromSlash(f.Name)
		if strings.HasPrefix(name, string(os.PathSeparator)) || strings.Contains(name, "..") {
			return fmt.Errorf("unsafe archive entry %q", f.Name)
		}
		target := filepath.Clean(filepath.Join(dstDir, name))
		if !strings.HasPrefix(target, cleanDst) {
			return fmt.Errorf("archive entry escapes destination: %q", f.Name)
		}
		realParent, err := ensureRealParentInsideRoot(dstDir, name, realRoot)
		if err != nil {
			return err
		}
		realTarget := filepath.Join(realParent, filepath.Base(target))
		if !isWithinRoot(realTarget, realRoot) {
			return fmt.Errorf("archive entry escapes destination: %q", f.Name)
		}
		if f.FileInfo().Mode()&os.ModeSymlink != 0 {
			// Only allow safe relative symlinks whose resolved destination stays strictly inside realRoot.
			rc, err := f.Open()
			if err != nil {
				return err
			}
			linkBytes, _ := io.ReadAll(io.LimitReader(rc, 2048))
			_ = rc.Close()
			linkTarget := strings.TrimSpace(string(linkBytes))
			if linkTarget == "" || filepath.IsAbs(linkTarget) || strings.ContainsRune(linkTarget, 0) {
				continue
			}
			resolved := filepath.Clean(filepath.Join(realParent, linkTarget))
			if !isWithinRoot(resolved, realRoot) {
				continue
			}
			_ = os.Remove(realTarget)
			_ = os.Symlink(linkTarget, realTarget)
			continue
		}
		if f.FileInfo().IsDir() {
			if fi, lerr := os.Lstat(realTarget); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("archive directory collides with symlink: %q", f.Name)
			}
			if err := os.MkdirAll(realTarget, 0o755); err != nil {
				return err
			}
			continue
		}
		if fi, lerr := os.Lstat(realTarget); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("archive file collides with symlink: %q", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		mode := f.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		out, err := os.OpenFile(realTarget, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			_ = rc.Close()
			return err
		}
		n, copyErr := io.Copy(out, io.LimitReader(rc, maxExtractedBytes-totalBytes+1))
		_ = out.Close()
		_ = rc.Close()
		if copyErr != nil {
			return copyErr
		}
		totalBytes += n
		if totalBytes > maxExtractedBytes {
			return errors.New("browser archive exceeds safety size limit")
		}
	}
	return nil
}

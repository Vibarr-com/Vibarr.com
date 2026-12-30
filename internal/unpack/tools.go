package unpack

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// toolsDirName is the folder that holds bundled command-line tools, next to
// the executable or inside the configuration folder.
const toolsDirName = "tools"

var toolConfig struct {
	sync.RWMutex
	configDir string
	excluded  []string
}

// executablePath and systemToolDirs are replaced in tests.
var (
	executablePath = os.Executable
	systemToolDirs = func() []string {
		return append(wellKnownToolDirs(), filepath.SplitList(os.Getenv("PATH"))...)
	}
)

// SetToolsConfigDir tells tool discovery where the configuration folder is,
// so tools placed in its "tools" subfolder are found.
func SetToolsConfigDir(dir string) {
	toolConfig.Lock()
	toolConfig.configDir = strings.TrimSpace(dir)
	toolConfig.Unlock()
}

// ExcludeToolDirs names folders, such as download and media folders, from
// which a tool must never be run even if PATH points into them.
func ExcludeToolDirs(dirs ...string) {
	toolConfig.Lock()
	toolConfig.excluded = nil
	for _, d := range dirs {
		if d = strings.TrimSpace(d); d != "" {
			toolConfig.excluded = append(toolConfig.excluded, filepath.Clean(d))
		}
	}
	toolConfig.Unlock()
}

// FindTool resolves an external tool by executable name. It is the single
// place tools are located. The search order is: a "tools" folder next to the
// running executable, "tools" inside the configuration folder, the usual
// install locations for the platform, then PATH. Relative PATH entries
// (including the current folder) and excluded folders are never used, and
// only a regular executable file is accepted.
func FindTool(name string) (path string, found bool) {
	if name == "" || strings.ContainsAny(name, `/\`) {
		return "", false
	}
	toolConfig.RLock()
	configDir := toolConfig.configDir
	excluded := append([]string(nil), toolConfig.excluded...)
	toolConfig.RUnlock()
	if configDir == "" {
		configDir = strings.TrimSpace(os.Getenv("VIBARR_CONFIG_DIR"))
	}

	var dirs []string
	if exe, err := executablePath(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		dirs = append(dirs, filepath.Join(filepath.Dir(exe), toolsDirName))
	}
	if configDir != "" {
		dirs = append(dirs, filepath.Join(configDir, toolsDirName))
	}
	dirs = append(dirs, systemToolDirs()...)

	fileNames := []string{name}
	if runtime.GOOS == "windows" {
		fileNames = []string{name + ".exe"}
	}
	for _, dir := range dirs {
		if dir == "" || !filepath.IsAbs(dir) || insideAny(dir, excluded) {
			continue
		}
		for _, fileName := range fileNames {
			candidate := filepath.Join(dir, fileName)
			if isExecutableFile(candidate) {
				return candidate, true
			}
		}
	}
	return "", false
}

func wellKnownToolDirs() []string {
	if runtime.GOOS == "windows" {
		var dirs []string
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432"} {
			if root := os.Getenv(env); root != "" {
				dirs = append(dirs, filepath.Join(root, "7-Zip"), filepath.Join(root, "WinRAR"))
			}
		}
		return dirs
	}
	return []string{"/usr/local/bin", "/usr/bin", "/bin", "/opt/homebrew/bin", "/opt/local/bin"}
}

// insideAny reports whether dir is one of roots or lies beneath one.
func insideAny(dir string, roots []string) bool {
	dir = filepath.Clean(dir)
	for _, root := range roots {
		if dir == root || strings.HasPrefix(dir, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// isExecutableFile reports whether path is a regular file that can be run.
func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	return runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0
}

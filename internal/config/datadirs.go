package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
)

// containerDataRoot is the data volume of the container image. Installs that have it keep using
// it; installs without it default to a "Vibarr" folder in the user's home instead.
const containerDataRoot = "/data"

var besideRoot atomic.Value // string

// Under go test the defaults live in a temporary folder, so tests never write into the home
// folder of whoever runs them.
func init() {
	if testing.Testing() {
		besideRoot.Store(filepath.Join(os.TempDir(), "vibarr-test-data-"+strconv.Itoa(os.Getpid())))
	}
}

// DefaultMediaDir is the library folder used until one is chosen in Settings.
func DefaultMediaDir() string { return defaultDataDir("media") }

// DefaultStagingDir is the download folder used until one is chosen in Settings.
func DefaultStagingDir() string { return defaultDataDir("staging") }

// DataFolderBeside is the folder next to a chosen config folder that holds the default media and
// staging folders, so a second install never shares the home folder's downloads.
func DataFolderBeside(configDir string) string { return filepath.Clean(configDir) + "-data" }

// UseDataFolderBeside switches the defaults to DataFolderBeside(configDir).
func UseDataFolderBeside(configDir string) { besideRoot.Store(DataFolderBeside(configDir)) }

// HasContainerDataRoot reports whether the container data volume is present.
func HasContainerDataRoot() bool { return hasContainerRoot(runtime.GOOS, isDir) }

// hasContainerRoot ignores Windows, where "/data" means a folder on the current drive.
func hasContainerRoot(goos string, isDir func(string) bool) bool {
	return goos != "windows" && isDir(containerDataRoot)
}

func defaultDataDir(name string) string {
	home, _ := os.UserHomeDir()
	root, _ := besideRoot.Load().(string)
	if home == "" && root == "" && runtime.GOOS == "windows" {
		root = windowsDataRoot(os.Getenv)
	}
	return dataDirFor(name, HasContainerDataRoot(), root, home)
}

// windowsDataRoot holds the default folders on Windows when the account has no home folder (a
// service started with a bare environment). "/data" has no drive there and would follow whichever
// drive Vibarr was started from.
func windowsDataRoot(getenv func(string) string) string {
	drive := getenv("SystemDrive")
	if len(drive) != 2 || drive[1] != ':' || !isDriveLetter(drive[0]) {
		drive = "C:"
	}
	return drive + `\Vibarr`
}

func isDriveLetter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

func dataDirFor(name string, hasContainerRoot bool, besideRoot, home string) string {
	switch {
	case hasContainerRoot:
		return containerDataRoot + "/" + name
	case besideRoot != "":
		return filepath.Join(besideRoot, name)
	case home == "":
		return containerDataRoot + "/" + name
	}
	return filepath.Join(home, "Vibarr", name)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

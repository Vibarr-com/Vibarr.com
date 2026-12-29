package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDataDirUsesContainerVolumeWhenPresent(t *testing.T) {
	if got := dataDirFor("media", true, "", "/home/someone"); got != "/data/media" {
		t.Fatalf("with the data volume present = %q, want /data/media", got)
	}
}

func TestDataDirFallsBackToHomeFolderWithoutContainerVolume(t *testing.T) {
	home := t.TempDir()
	if got, want := dataDirFor("staging", false, "", home), filepath.Join(home, "Vibarr", "staging"); got != want {
		t.Fatalf("without the data volume = %q, want %q", got, want)
	}
}

func TestDataDirKeepsContainerPathWhenHomeIsUnknown(t *testing.T) {
	if got := dataDirFor("media", false, "", ""); got != "/data/media" {
		t.Fatalf("with no home folder = %q, want /data/media", got)
	}
}

func TestDefaultDirsAreDistinctAbsolutePaths(t *testing.T) {
	media, staging := DefaultMediaDir(), DefaultStagingDir()
	if media == staging {
		t.Fatalf("media and staging defaults must differ, both %q", media)
	}
	if filepath.Base(media) != "media" || filepath.Base(staging) != "staging" {
		t.Fatalf("unexpected defaults: %q, %q", media, staging)
	}
}

func TestDataDirFollowsChosenConfigFolder(t *testing.T) {
	cfgDir := filepath.Join(t.TempDir(), "config")
	root := DataFolderBeside(cfgDir)
	if got, want := dataDirFor("staging", false, root, "/home/someone"), filepath.Join(cfgDir+"-data", "staging"); got != want {
		t.Fatalf("with a chosen config folder = %q, want %q", got, want)
	}
	if got := dataDirFor("media", true, root, "/home/someone"); got != "/data/media" {
		t.Fatalf("the container data volume must still win, got %q", got)
	}
}

func TestDataFolderOnTheWindowsDriveIsNotTheContainerVolume(t *testing.T) {
	exists := func(string) bool { return true }
	if hasContainerRoot("windows", exists) {
		t.Fatal(`a C:\data folder on Windows must not be taken for the container data volume`)
	}
	if !hasContainerRoot("linux", exists) {
		t.Fatal("the container data volume was not recognised on Linux")
	}
	if hasContainerRoot("linux", func(string) bool { return false }) {
		t.Fatal("no /data folder, no container volume")
	}
}

func TestTestsNeverUseTheRealHomeFolder(t *testing.T) {
	if HasContainerDataRoot() {
		t.Skip("the container data volume is used instead")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no home folder")
	}
	for _, dir := range []string{DefaultMediaDir(), DefaultStagingDir()} {
		if strings.HasPrefix(dir, filepath.Join(home, "Vibarr")) {
			t.Fatalf("under go test the default folder %q is in the home folder", dir)
		}
	}
}

func TestConfigFolderOnTheWindowsDriveIsNotTheContainerVolume(t *testing.T) {
	yes := func(string) bool { return true }
	no := func(string) bool { return false }
	cases := []struct {
		name                   string
		goos                   string
		writable, holdsInstall func(string) bool
		want                   bool
	}{
		{`an unrelated C:\config folder`, "windows", yes, no, false},
		{"no such folder on Windows", "windows", no, no, false},
		{"an install already living there on Windows keeps working", "windows", yes, yes, true},
		{"container volume on Linux", "linux", yes, no, true},
		{"no volume on Linux", "linux", no, no, false},
		{"macOS", "darwin", yes, no, true},
		{"FreeBSD", "freebsd", yes, no, true},
	}
	for _, tc := range cases {
		if got := hasContainerConfigDir(tc.goos, tc.writable, tc.holdsInstall); got != tc.want {
			t.Errorf("%s: container config folder = %v, want %v", tc.name, got, tc.want)
		}
	}
	probed := false
	hasContainerConfigDir("windows", func(string) bool { probed = true; return true }, no)
	if probed {
		t.Fatal("Windows must not write a probe file into a config folder on the current drive")
	}
}

func TestOnlyAFolderWithTheDatabaseHoldsAnInstall(t *testing.T) {
	dir := t.TempDir()
	if holdsInstall(dir) {
		t.Fatal("an empty folder holds no install")
	}
	if err := os.Mkdir(filepath.Join(dir, "vibarr.db"), 0o700); err != nil {
		t.Fatal(err)
	}
	if holdsInstall(dir) {
		t.Fatal("a folder named like the database is not an install")
	}
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "vibarr.db"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !holdsInstall(other) {
		t.Fatal("a folder with the database file holds an install")
	}
}

func TestWindowsDefaultFoldersWithoutAHomeFolderNameADrive(t *testing.T) {
	cases := []struct{ systemDrive, want string }{
		{"C:", `C:\Vibarr`},
		{"D:", `D:\Vibarr`},
		{"e:", `e:\Vibarr`},
		{"", `C:\Vibarr`},
		{`C:\`, `C:\Vibarr`},
		{"1:", `C:\Vibarr`},
		{`\\server\share`, `C:\Vibarr`},
	}
	for _, tc := range cases {
		got := windowsDataRoot(func(key string) string {
			if key == "SystemDrive" {
				return tc.systemDrive
			}
			return ""
		})
		if got != tc.want {
			t.Errorf("SystemDrive=%q: data root = %q, want %q", tc.systemDrive, got, tc.want)
		}
	}
}

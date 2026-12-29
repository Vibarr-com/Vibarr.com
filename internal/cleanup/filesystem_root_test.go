package cleanup

import (
	"runtime"
	"testing"
)

func TestIsFilesystemRoot(t *testing.T) {
	cases := map[string]bool{
		"/":             true,
		"//":            true,
		"/.":            true,
		"/media/..":     true,
		"/media":        false,
		"/media/movies": false,
		"media":         false,
		".":             false,
	}
	if runtime.GOOS == "windows" {
		cases = map[string]bool{
			`C:\`:              true,
			`c:/`:              true,
			`C:\Media\..`:      true,
			`\\nas\share`:      true,
			`\\nas\share\`:     true,
			`C:\Media`:         false,
			`\\nas\share\film`: false,
			`Media`:            false,
		}
	}
	for dir, want := range cases {
		if got := isFilesystemRoot(dir); got != want {
			t.Errorf("isFilesystemRoot(%q) = %v, want %v", dir, got, want)
		}
	}
}

func TestResolveForDeleteRefusesAFilesystemRootAsLibraryFolder(t *testing.T) {
	root := "/"
	if runtime.GOOS == "windows" {
		root = `C:\`
	}
	for _, rel := range []string{"etc/hosts.mkv", "Movies/a.mkv", "a.mkv"} {
		if target, _, _, reason := ResolveForDelete(root, rel); reason == "" || target != "" {
			t.Errorf("ResolveForDelete(%q, %q) = %q, reason %q; want a refusal", root, rel, target, reason)
		}
	}
}

package diagnostics

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// rawErrorMarkers are fragments of operating-system error text that must never reach the owner.
var rawErrorMarkers = []string{"no such file", "permission denied", "operation not permitted", "read-only file system", "no space left", "not a directory", ".vibarr_", "errno"}

func assertPlain(t *testing.T, detail string) {
	t.Helper()
	low := strings.ToLower(detail)
	for _, m := range rawErrorMarkers {
		if strings.Contains(low, m) {
			t.Errorf("detail shows raw system error text %q: %s", m, detail)
		}
	}
}

func lockedDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a user that folder permissions apply to")
	}
	dir := filepath.Join(t.TempDir(), "media")
	if err := os.Mkdir(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	return dir
}

func TestMountCheckMissingFolderSaysSoInPlainWords(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gone")
	res := checkMountWritableSync("Media Library Mount", dir)
	if res == nil || res.Status != "error" || !res.missing {
		t.Fatalf("missing folder = %+v, want error marked missing", res)
	}
	assertPlain(t, res.Detail)
	if !strings.Contains(res.Detail, "does not exist") || !strings.Contains(res.Detail, "Root Folders") {
		t.Errorf("detail lacks the cause or the next step: %s", res.Detail)
	}
}

func TestMountCheckNoWritePermissionSaysSoInPlainWords(t *testing.T) {
	dir := lockedDir(t)
	res := checkMountWritableSync("Media Library Mount", dir)
	if res == nil || res.Status != "error" {
		t.Fatalf("folder without write permission = %+v, want error", res)
	}
	assertPlain(t, res.Detail)
	if !strings.Contains(res.Detail, "not allowed to write") || !strings.Contains(res.Detail, "PUID") {
		t.Errorf("detail lacks the cause or the next step: %s", res.Detail)
	}
}

func TestMountCheckUnreadableParentIsNotCalledMissing(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a user that folder permissions apply to")
	}
	parent := filepath.Join(t.TempDir(), "share")
	dir := filepath.Join(parent, "media")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	res := checkMountWritableSync("Media Library Mount", dir)
	if res == nil || res.Status != "error" || res.missing {
		t.Fatalf("folder behind a locked parent = %+v, want error not marked missing", res)
	}
	assertPlain(t, res.Detail)
	if strings.Contains(res.Detail, "does not exist") || !strings.Contains(res.Detail, "not allowed to open") {
		t.Errorf("detail names the wrong cause: %s", res.Detail)
	}
}

func TestFolderNotWritableDetailNamesEachCause(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{&os.PathError{Op: "open", Path: "/media/.vibarr_rw_probe_1", Err: syscall.EROFS}, "read-only"},
		{&os.PathError{Op: "open", Path: "/media/.vibarr_rw_probe_1", Err: syscall.EACCES}, "not allowed to write"},
		{&os.PathError{Op: "open", Path: "/media/.vibarr_rw_probe_1", Err: syscall.ENOSPC}, "is full"},
		{&os.PathError{Op: "open", Path: "/media/.vibarr_rw_probe_1", Err: syscall.EIO}, "did not respond normally"},
	}
	for _, c := range cases {
		got := folderNotWritableDetail("/media", c.err)
		assertPlain(t, got)
		if !strings.Contains(got, c.want) {
			t.Errorf("%v: detail %q lacks %q", c.err, got, c.want)
		}
	}
}

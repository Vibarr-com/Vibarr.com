//go:build !windows

package diagnostics

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestValidatePathCreatesFolderThatHonoursUmask(t *testing.T) {
	old := syscall.Umask(0o002)
	t.Cleanup(func() { syscall.Umask(old) })

	target := filepath.Join(t.TempDir(), "media")
	if res := ValidatePath(target, "", true); res.Status != "ok" {
		t.Fatalf("create: %+v", res)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o775 {
		t.Fatalf("with UMASK 002 the shared group must be able to write: mode %o", got)
	}
}

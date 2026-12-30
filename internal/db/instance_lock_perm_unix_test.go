//go:build !windows

package db

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestLockConfigDirPermissionDeniedSaysSoAndDoesNotSuggestTheOverride(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	_, err := LockConfigDir(dir)
	if err == nil {
		t.Fatal("lock in a read-only folder must fail")
	}
	if !errors.Is(err, ErrConfigDirNotWritable) {
		t.Fatalf("want ErrConfigDirNotWritable, got %v", err)
	}
	if strings.Contains(err.Error(), AllowNoInstanceLockEnv) {
		t.Fatalf("a permission problem must not point at the lock override: %v", err)
	}
	if !strings.Contains(err.Error(), "PUID") {
		t.Fatalf("message should say how to fix it in Docker: %v", err)
	}
}

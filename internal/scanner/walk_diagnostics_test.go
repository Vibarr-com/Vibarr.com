package scanner

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWalkReportsUnreadableDirsAndSkippedSymlinkDirs(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX permission bits required")
	}

	root := t.TempDir()
	lockedSub := filepath.Join(root, "LockedFolder")
	targetSub := filepath.Join(root, "RealShow")
	if err := os.MkdirAll(lockedSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(targetSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetSub, "Show.S01E01.mkv"), make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetSub, filepath.Join(root, "LinkedShow")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(lockedSub, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lockedSub, 0o755) })

	cands, stats, err := Walk(context.Background(), root, WalkOptions{})
	if err != nil {
		t.Fatalf("Walk with unreadable subfolder should still succeed: %v", err)
	}
	if len(cands) != 1 {
		t.Fatalf("expected 1 video candidate, got %d", len(cands))
	}
	if stats.UnreadableDirs != 1 {
		t.Fatalf("UnreadableDirs = %d, want 1", stats.UnreadableDirs)
	}
	if stats.SkippedSymlinkDirs != 1 {
		t.Fatalf("SkippedSymlinkDirs = %d, want 1", stats.SkippedSymlinkDirs)
	}

	// If the start folder itself is unreadable, Walk must return an error rather than pretending the library is empty.
	if _, _, err := Walk(context.Background(), root, WalkOptions{SubPath: "LockedFolder"}); err == nil {
		t.Fatalf("expected error when start folder itself is unreadable")
	}
}

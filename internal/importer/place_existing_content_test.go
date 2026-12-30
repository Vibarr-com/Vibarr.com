package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestPlaceFileTreatsIdenticalCopyTargetAsExisting(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mediaDir, "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}

	payload := []byte("identical-video-bytes-after-cross-fs-copy-crash-recovery")
	src := filepath.Join(stageDir, "Film.2025.mkv")
	dst := filepath.Join(mediaDir, "Movies", "Film (2025).mkv")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	// Separate inode with identical bytes (simulating crash after cross-device copy rename before DB commit).
	if err := os.WriteFile(dst, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	var linkErr error
	mode, err := placeFileInner(context.Background(), mediaDir, src, dst, false, &linkErr)
	if err != nil {
		t.Fatalf("expected identical target file to be treated as existing, got err=%v", err)
	}
	if mode != "existing" {
		t.Fatalf("mode = %q, want existing", mode)
	}

	// A different file already at dst MUST still be rejected with ErrTargetExists (never clobbered).
	dstDiff := filepath.Join(mediaDir, "Movies", "Other (2025).mkv")
	if err := os.WriteFile(dstDiff, []byte("different-existing-file-content-do-not-overwrite!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := placeFileInner(context.Background(), mediaDir, src, dstDiff, false, &linkErr); err != ErrTargetExists {
		t.Fatalf("different target file got err=%v, want ErrTargetExists", err)
	}
}

package unpack

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestJoinRemovesPartialFileFromInterruptedRun(t *testing.T) {
	dir := t.TempDir()
	whole := bytes.Repeat([]byte("split video stream "), 500)
	writeParts(t, dir, "movie.mkv", whole, 3000)
	leftover := filepath.Join(dir, stagePrefix+"join-123456")
	if err := os.WriteFile(leftover, whole[:4000], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := JoinSplitFiles(context.Background(), dir, nil); err != nil {
		t.Fatalf("join: %v", err)
	}
	if _, err := os.Lstat(leftover); !os.IsNotExist(err) {
		t.Fatalf("partial file from an interrupted join is still there")
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "movie.mkv")); !bytes.Equal(got, whole) {
		t.Fatalf("joined file is wrong")
	}
}

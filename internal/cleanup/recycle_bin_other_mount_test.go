package cleanup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestFileOnAnotherMountIsReportedPlainly(t *testing.T) {
	dbm, svc, media := openRecycleBinService(t)
	code := syscall.EXDEV
	if os.PathSeparator == '\\' {
		code = syscall.Errno(17) // ERROR_NOT_SAME_DEVICE
	}
	renameIntoTrash = func(src, dst string) error {
		return &os.LinkError{Op: "rename", Old: src, New: dst, Err: code}
	}
	t.Cleanup(func() { renameIntoTrash = os.Rename })

	abs := filepath.Join(media, "movie.mkv")
	if err := os.WriteFile(abs, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	it := RunItem{Kind: "slot", ItemID: 1, TitleID: 1, TitleName: "Sample", RelPath: "movie.mkv"}
	err := svc.moveToTrash(context.Background(), media, "", abs, nil, it, 1, 5)
	if !errors.Is(err, ErrOtherMount) {
		t.Fatalf("move across mounts = %v, want ErrOtherMount", err)
	}
	if err.Error() != ErrOtherMount.Error() {
		t.Fatalf("the owner would read %q", err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Fatalf("the file must stay where it was: %v", err)
	}
	var rows int
	if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM library_trash").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("recycle bin rows = %d (%v), want none", rows, err)
	}
}

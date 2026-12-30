package cleanup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestTrashTitleFilesListsEachLibraryFolderOnce(t *testing.T) {
	list := folderHasEntries
	defer func() { folderHasEntries = list }()
	calls := map[string]int{}
	folderHasEntries = func(dir string) bool {
		calls[dir]++
		return list(dir)
	}
	_, svc, mediaDir, tid := seedShow(t, showPaths(12))
	res, err := svc.TrashTitleFiles(context.Background(), tid, "tv")
	if err != nil || res.Moved != 12 {
		t.Fatalf("TrashTitleFiles = %+v, %v", res, err)
	}
	if calls[mediaDir] != 1 {
		t.Fatalf("library folder listed %d times, want once", calls[mediaDir])
	}
}

func TestTrashTitleFilesRefusesWhenTheFolderGoesOfflineDuringTheCheck(t *testing.T) {
	list := folderHasEntries
	defer func() { folderHasEntries = list }()
	_, svc, mediaDir, tid := seedShow(t, []string{"One.mkv", "Two.mkv"})
	folderHasEntries = func(dir string) bool {
		ok := list(dir)
		_ = os.Remove(filepath.Join(mediaDir, "One.mkv"))
		_ = os.Remove(filepath.Join(mediaDir, "Two.mkv"))
		return ok
	}
	if res, err := svc.TrashTitleFiles(context.Background(), tid, "tv"); !errors.Is(err, ErrTitleFilesRefused) {
		t.Fatalf("want a refusal, got %+v %v", res, err)
	}
}

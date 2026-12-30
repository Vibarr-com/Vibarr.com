package api

import (
	"path/filepath"
	"testing"
)

func TestFolderPickerOffersEveryDrive(t *testing.T) {
	second, third, fourth := t.TempDir(), t.TempDir(), t.TempDir()
	emptyReader := filepath.Join(second, "no-disc")
	offlineShare := filepath.Join(second, "offline-share")
	old := fsDrives
	t.Cleanup(func() { fsDrives = old })
	fsDrives = func() (local, network []string) {
		return []string{second, emptyReader, third, fourth}, []string{offlineShare, second}
	}

	times := map[string]int{}
	for _, link := range (&Server{}).fsQuickRoots(third, "") {
		times[link.Path]++
	}
	for _, want := range []string{second, third, fourth, offlineShare} {
		if times[want] != 1 {
			t.Errorf("%s is offered %d times, want once", want, times[want])
		}
	}
	if times[emptyReader] != 0 {
		t.Error("a drive that cannot be opened is offered")
	}
}

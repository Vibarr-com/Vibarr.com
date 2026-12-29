package downloads

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// A paused (or restarted) multi-file download must keep the files it already finished.
func TestNativeUsenetPauseResumeKeepsFinishedFiles(t *testing.T) {
	srv := nntptest.New()
	files := []nntptest.File{
		{Name: "Show.S01E01.1080p.mkv", Size: 96 << 10, SegSize: 4 << 10, Seed: 1, Prefix: mkvMagic},
		{Name: "Show.S01E02.1080p.mkv", Size: 96 << 10, SegSize: 4 << 10, Seed: 2, Prefix: mkvMagic},
		{Name: "Show.S01E03.1080p.mkv", Size: 96 << 10, SegSize: 4 << 10, Seed: 3, Prefix: mkvMagic},
	}
	srv.AddSet("pack", files)
	secondFileStarted := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	srv.Fault = func(set string, file, part, attempt int) nntptest.Fault {
		if file == 1 {
			once.Do(func() { close(secondFileStarted) })
			<-release // hold file 2 until the test has paused the job
		}
		return nntptest.FaultNone
	}
	h := newNativeHarness(t, srv, 4)
	id := h.submit("pack", "Show.S01.1080p.WEB-DL", "")

	select {
	case <-secondFileStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("download never reached the second file")
	}
	// The other connections finish the first file while the second one is held back.
	dir := h.outputDir(id)
	first := filepath.Join(dir, files[0].Name)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if st, err := os.Stat(first); err == nil && st.Size() == files[0].Size {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first file was never finished")
		}
	}
	if err := h.svc.native.PauseJob(id, true); err != nil {
		t.Fatalf("pause: %v", err)
	}
	close(release)
	h.waitIdle()

	if err := h.svc.native.PauseJob(id, false); err != nil {
		t.Fatalf("resume: %v", err)
	}
	done := h.waitCompleted(id, 20*time.Second)
	if done.Failed {
		t.Fatalf("resumed job failed: %s", done.FailReason)
	}
	assertFilesIdentical(t, dir, files)
	if got := payloadFiles(t, dir); len(got) != len(files) {
		t.Fatalf("expected exactly %d files in Staging, got %v", len(files), got)
	}
}

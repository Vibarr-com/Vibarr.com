package downloads

import (
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// A Staging drive that fills up in the middle of a write pauses the download without holding
// provider connections, and the download goes on by itself, keeping what it had, once there is room.
func TestNativeUsenetDiskFullMidWritePausesAndResumesOnItsOwn(t *testing.T) {
	oldEvery, oldWrite := diskBrakeRecheckEvery, writeSegmentAt
	diskBrakeRecheckEvery = 50 * time.Millisecond
	var full atomic.Bool
	var writes, refused atomic.Int64
	writeSegmentAt = func(fh *os.File, p []byte, off int64) (int, error) {
		if writes.Add(1) > 80 {
			full.Store(true)
		}
		if full.Load() {
			refused.Add(1)
			return 0, &os.PathError{Op: "write", Path: fh.Name(), Err: syscall.ENOSPC}
		}
		return oldWrite(fh, p, off)
	}
	t.Cleanup(func() { diskBrakeRecheckEvery, writeSegmentAt = oldEvery, oldWrite })

	const segs, conns = 200, 4
	files := []nntptest.File{{Name: "Full.Movie.1080p.mkv", Size: segs * 4096, SegSize: 4096, Seed: 31, Prefix: mkvMagic}}
	srv := nntptest.New()
	srv.AddSet("full", files)
	h := newProviderHarness(t, srv, conns)
	h.svc.native.SetFreeBytesForTest(func(string) (uint64, error) {
		if full.Load() {
			return 0, nil
		}
		return 1 << 40, nil
	})
	id := h.submit("full", "Full.Movie.1080p.WEB-DL", "")
	it := h.waitQueue(id, 20*time.Second, "a pause that says the drive is full", func(it *LiveQueueItem) bool {
		return it != nil && it.Paused && strings.Contains(it.Status, "Staging drive is full")
	})
	if strings.Contains(it.Status, "no space left") || strings.Contains(it.Status, "write /") {
		t.Fatalf("status shows raw error text: %s", it.Status)
	}
	h.waitIdle()
	servedWhenFull := srv.Stats().Bodies
	time.Sleep(300 * time.Millisecond) // several re-checks while the drive is still full
	if got := srv.Stats().Bodies; got != servedWhenFull {
		t.Fatalf("articles were fetched while the drive was full: %d, then %d", servedWhenFull, got)
	}
	if it := h.queueItem(id); it == nil || !it.Paused {
		t.Fatalf("job should still be paused while the drive is full: %+v", it)
	}

	writes.Store(-1 << 40)
	full.Store(false)
	done := h.waitCompleted(id, 30*time.Second)
	if done.Failed {
		t.Fatalf("job failed after the drive had room again: %s", done.FailReason)
	}
	assertFilesIdentical(t, h.outputDir(id), files)
	if refused.Load() == 0 {
		t.Fatal("no write was refused; the test proves nothing")
	}
	if got := srv.Stats().Bodies; got > segs+3*conns {
		t.Fatalf("server answered %d BODY requests for %d articles", got, segs)
	}
}

// A drive that reports free space but refuses every write (a quota, no inodes left) must not be
// retried at full pace for ever: each failed automatic resume waits longer than the one before.
func TestNativeUsenetDriveThatRefusesWritesIsRetriedLessAndLess(t *testing.T) {
	oldEvery, oldWrite := diskBrakeRecheckEvery, writeSegmentAt
	diskBrakeRecheckEvery = 20 * time.Millisecond
	var refuse atomic.Bool
	refuse.Store(true)
	var attempts atomic.Int64
	writeSegmentAt = func(fh *os.File, p []byte, off int64) (int, error) {
		if refuse.Load() {
			attempts.Add(1)
			return 0, &os.PathError{Op: "write", Path: fh.Name(), Err: syscall.EDQUOT}
		}
		return oldWrite(fh, p, off)
	}
	t.Cleanup(func() { diskBrakeRecheckEvery, writeSegmentAt = oldEvery, oldWrite })

	const segs = 60
	files := []nntptest.File{{Name: "Quota.Movie.1080p.mkv", Size: segs * 4096, SegSize: 4096, Seed: 41, Prefix: mkvMagic}}
	srv := nntptest.New()
	srv.AddSet("quota", files)
	h := newProviderHarness(t, srv, 1)
	id := h.submit("quota", "Quota.Movie.1080p.WEB-DL", "")
	h.waitQueue(id, 20*time.Second, "a pause that says the drive is full", func(it *LiveQueueItem) bool {
		return it != nil && it.Paused && strings.Contains(it.Status, "Staging drive is full")
	})
	for end := time.Now().Add(1500 * time.Millisecond); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		h.svc.native.signalWake() // the engine looks at its queue far more often than in real life
	}
	if got := attempts.Load(); got > 12 {
		t.Fatalf("the full drive was written to %d times in 1.5 s; automatic retries must slow down", got)
	}

	// Once writes work again the download finishes by itself and later pauses start afresh.
	refuse.Store(false)
	done := h.waitCompleted(id, 30*time.Second)
	if done.Failed {
		t.Fatalf("job failed after the drive accepted writes again: %s", done.FailReason)
	}
	assertFilesIdentical(t, h.outputDir(id), files)
}

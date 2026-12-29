package torrent

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// A download holds its pieces and asks for no more while the drive is nearly full, then
// finishes on its own once there is room.
func TestTorrentDownloadHoldsWhileDriveIsNearlyFull(t *testing.T) {
	const pieceLen = 2 * BlockSize
	var free atomic.Uint64
	var unreadable atomic.Bool
	oldFree, oldEvery := freeBytes, diskCheckEvery
	t.Cleanup(func() { freeBytes, diskCheckEvery = oldFree, oldEvery })
	freeBytes = func(string) (uint64, error) {
		if unreadable.Load() {
			return 0, errors.New("no answer")
		}
		return free.Load(), nil
	}
	diskCheckEvery = 5 * time.Millisecond
	free.Store(minFreeBytes)

	tor, content := unitTorrent(t, 4*pieceLen, pieceLen)
	p := unitPeer(t, tor)
	tor.mu.Lock()
	tor.fillRequestsLocked(p)
	tor.mu.Unlock()
	tor.wg.Add(1)
	go tor.writeLoop(tor.ctx)
	state := func() string {
		tor.mu.Lock()
		defer tor.mu.Unlock()
		return tor.stateLocked()
	}
	if s := state(); s != "downloading" {
		t.Fatalf("a drive with room must not hold the download, got %q", s)
	}

	free.Store(minFreeBytes - 1)
	waitFor(t, 5*time.Second, "the download to pause", func() bool { return state() == "paused" })
	for idx := range inflightPieces(tor, p) {
		deliverPiece(t, tor, p, idx, content)
	}
	unreadable.Store(true)
	time.Sleep(50 * time.Millisecond)
	if n := len(inflightPieces(tor, p)); n != 0 {
		t.Fatalf("asked for %d more pieces on a nearly full drive", n)
	}
	if tor.store.AnyFileExists() || state() != "paused" {
		t.Fatalf("a piece was written to a nearly full drive (state %q)", state())
	}

	free.Store(minFreeBytes)
	unreadable.Store(false)
	waitFor(t, 5*time.Second, "the download to finish", func() bool {
		for idx := range inflightPieces(tor, p) {
			deliverPiece(t, tor, p, idx, content)
		}
		tor.mu.Lock()
		defer tor.mu.Unlock()
		return tor.completeLocked()
	})
	got, err := os.ReadFile(filepath.Clean(tor.store.ContentPath()))
	if err != nil || string(got) != string(content) {
		t.Fatalf("the finished file is wrong (%d bytes, %v)", len(got), err)
	}
}

// Stopping a held download returns at once and clears the hold.
func TestTorrentStopWhileDriveIsNearlyFull(t *testing.T) {
	oldFree := freeBytes
	t.Cleanup(func() { freeBytes = oldFree })
	freeBytes = func(string) (uint64, error) { return 0, nil }
	tor, content := unitTorrent(t, 4*BlockSize, 2*BlockSize)
	tor.writeQ = append(tor.writeQ, pendingPiece{idx: 0, buf: content[:2*BlockSize]})
	tor.wg.Add(1)
	go tor.writeLoop(tor.ctx)
	waitFor(t, 5*time.Second, "the hold", func() bool {
		tor.mu.Lock()
		defer tor.mu.Unlock()
		return tor.lowDisk
	})
	finishesSoon(t, "stop", func() error { tor.e.stopTorrent(tor, false); return nil })
	tor.mu.Lock()
	defer tor.mu.Unlock()
	if tor.lowDisk {
		t.Fatal("a stopped torrent still shows as held")
	}
}

// A mount that reports no size at all is not treated as full.
func TestTorrentDownloadsToDriveThatReportsNoSize(t *testing.T) {
	oldFree, oldDrive := freeBytes, driveBytes
	t.Cleanup(func() { freeBytes, driveBytes = oldFree, oldDrive })
	freeBytes = func(string) (uint64, error) { return 0, nil }
	tor, _ := unitTorrent(t, 4*BlockSize, 2*BlockSize)

	driveBytes = func(string) (int64, int64, error) { return 0, 0, nil }
	if !tor.checkDiskSpace() {
		t.Fatal("a drive that reports no size held the download")
	}
	driveBytes = func(string) (int64, int64, error) { return 0, 1 << 40, nil }
	if tor.checkDiskSpace() {
		t.Fatal("a full drive did not hold the download")
	}
}

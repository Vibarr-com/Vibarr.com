package torrent

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

// A torrent that stopped because its data could not be flushed must still be checked again
// after a restart, even when a later state save went through.
func TestTorrentWriteErrorIsCheckedAgainAfterRestart(t *testing.T) {
	const pieceLen = 32 << 10
	data, content := buildTorrent(t, "again.bin", []testFile{{data: randomBytes(51, 3*pieceLen)}}, pieceLen, nil, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, nil)
	if _, err := e.AddTorrentBytes(data, AddOptions{Paused: true}); err != nil {
		t.Fatal(err)
	}
	e.lookup(mi.InfoHash).finishPiece(nil, 0, content[:pieceLen])
	orig := syncFile
	t.Cleanup(func() { syncFile = orig })
	syncFile = func(*os.File) error { return errors.New("input/output error") }
	e.saveState()
	syncFile = orig
	e.saveState()

	again := New(e.opts)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = again.Shutdown(ctx)
	})
	again.ensureLoaded()
	tr := again.lookup(mi.InfoHash)
	if tr == nil {
		t.Fatal("the torrent was not restored")
	}
	tr.mu.Lock()
	needsCheck, errMsg := tr.needsCheck, tr.errMsg
	tr.mu.Unlock()
	if errMsg == "" || !needsCheck {
		t.Fatalf("a torrent that stopped on a write error was restored without a pending check (error %q)", errMsg)
	}
}

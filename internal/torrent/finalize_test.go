package torrent

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// When the last step of a download (creating empty files, trimming) fails, the torrent must
// show a write error instead of being handed over as a finished download.
func TestTorrentFinalizeFailureIsNotReportedAsComplete(t *testing.T) {
	const pieceLen = 32 << 10
	files := []testFile{
		{path: []string{"data.bin"}, data: randomBytes(31, 2*pieceLen)},
		{path: []string{"sub", "empty.nfo"}, data: nil},
	}
	data, content := buildTorrent(t, "Half.Done", files, pieceLen, nil, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	hash := mi.InfoHash.Hex()
	var completed atomic.Int32
	e := newTestEngine(t, nil)
	e.opts.OnCompleted = func(string) { completed.Add(1) }
	if _, err := e.AddTorrentBytes(data, AddOptions{Paused: true}); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(e.save, "torrents", hash, "Half.Done")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "sub"), []byte("in the way"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr := e.lookup(mi.InfoHash)
	tr.finishPiece(nil, 0, content[:pieceLen])
	tr.finishPiece(nil, 1, content[pieceLen:])
	time.Sleep(100 * time.Millisecond)
	st := mustStatus(t, e, hash)
	if st.Complete || st.CompletedAt != 0 || completed.Load() != 0 {
		t.Fatalf("a download whose last step failed was reported finished: %+v", st)
	}
	if st.State != "error" || !strings.HasPrefix(st.Error, "could not write to the save folder") {
		t.Fatalf("expected a write error, got state %q error %q", st.State, st.Error)
	}

	// Once the obstacle is gone, resuming checks the files again and finishes.
	if err := os.Remove(filepath.Join(folder, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := e.Resume(hash); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the torrent to finish after the fix", func() bool {
		s := mustStatus(t, e, hash)
		return s.Complete && s.CompletedAt != 0 && s.Error == ""
	})
	if _, err := os.Stat(filepath.Join(folder, "sub", "empty.nfo")); err != nil {
		t.Fatalf("the empty file was not created: %v", err)
	}
	waitFor(t, 5*time.Second, "the completion callback", func() bool { return completed.Load() == 1 })
}

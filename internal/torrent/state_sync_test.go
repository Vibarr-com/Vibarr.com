package torrent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The resume state must only list pieces whose data was flushed to disk first; otherwise a
// power cut leaves a torrent that claims pieces it does not have and is never re-checked.
func TestTorrentStateSaveFlushesPieceDataFirst(t *testing.T) {
	files := []testFile{{data: randomBytes(21, 100000)}}
	data, content := buildTorrent(t, "flush.bin", files, 32<<10, nil, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, nil)
	if _, err := e.AddTorrentBytes(data, AddOptions{Paused: true}); err != nil {
		t.Fatal(err)
	}
	tr := e.lookup(mi.InfoHash)
	tr.finishPiece(nil, 0, content[:32<<10])
	tr.store.mu.Lock()
	pending := len(tr.store.unsynced)
	tr.store.mu.Unlock()
	if pending != 1 {
		t.Fatalf("expected the written file to be waiting for a flush, got %d", pending)
	}
	e.saveState()
	tr.store.mu.Lock()
	pending = len(tr.store.unsynced)
	tr.store.mu.Unlock()
	if pending != 0 {
		t.Fatal("the resume state was saved while piece data was still unflushed")
	}
	raw, err := os.ReadFile(filepath.Join(e.opts.ConfigDir, stateFileName))
	if err != nil || !strings.Contains(string(raw), `"have"`) {
		t.Fatalf("the saved state does not list the finished piece: %v", err)
	}
	// A file closed before the flush is still flushed.
	tr.finishPiece(nil, 1, content[32<<10:64<<10])
	tr.store.Close()
	if err := tr.store.Sync(); err != nil {
		t.Fatal(err)
	}
	tr.store.mu.Lock()
	pending = len(tr.store.unsynced)
	tr.store.mu.Unlock()
	if pending != 0 {
		t.Fatal("a closed file was left unflushed")
	}
}

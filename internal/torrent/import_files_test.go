package torrent

import (
	"context"
	"testing"
)

// A kept stream that is not started must not hold its files open.
func TestImportSeededPiecesLeavesNoFileOpen(t *testing.T) {
	const pieceLen = 32 << 10
	payload := make([]byte, 4*pieceLen)
	for i := range payload {
		payload[i] = byte(i / 7)
	}
	mi, err := ParseMetaInfo(buildTestSingleFileTorrent(t, "kept.mkv", payload, pieceLen, nil))
	if err != nil {
		t.Fatal(err)
	}
	saveDir := t.TempDir()
	e := New(Options{AllowLocal: true, DefaultSaveDir: func() string { return saveDir }})
	cfg := DefaultConfig()
	cfg.Enabled = false
	cfg.RequireVPN = false
	cfg.SaveDir = saveDir
	if err := e.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Shutdown(context.Background()) })

	st, err := e.ImportSeededPieces(mi, AddOptions{Paused: true}, func(idx int) ([]byte, bool) {
		return payload[idx*pieceLen : (idx+1)*pieceLen], true
	})
	if err != nil {
		t.Fatal(err)
	}
	if st.DoneBytes != int64(len(payload)) {
		t.Fatalf("imported %d bytes, want %d", st.DoneBytes, len(payload))
	}
	tr := e.lookup(mi.InfoHash)
	tr.store.mu.Lock()
	open := len(tr.store.open)
	tr.store.mu.Unlock()
	if open != 0 {
		t.Fatalf("%d file(s) left open by a torrent that is not running", open)
	}
}

package torrent

import (
	"bytes"
	"context"
	"testing"
	"time"
)

// One peer asking for the metadata over and over must not be sent it without end: that would
// bypass the upload limit and pile megabytes into the peer's send queue.
func TestTorrentMetadataServedToOnePeerIsBounded(t *testing.T) {
	e := New(Options{})
	tr := newTorrent(e, InfoHash{7, 7, 7})
	tr.info = &MetaInfo{InfoBytes: bytes.Repeat([]byte("m"), metadataPieceSize*3)}
	_, cancel := context.WithCancel(context.Background())
	p := &peerConn{
		t:            tr,
		cancel:       cancel,
		ctrl:         make(chan []byte, 1024),
		done:         make(chan struct{}),
		metaInflight: map[int]time.Time{},
		inflight:     map[blockKey]time.Time{},
		remoteExt:    extHandshake{IDs: map[string]int{"ut_metadata": 2}},
		gotExt:       true,
	}
	tr.mu.Lock()
	tr.peers[p] = struct{}{}
	tr.mu.Unlock()
	const asks = 600
	for i := 0; i < asks; i++ {
		if err := tr.onMetadataMsg(p, metadataMsg{Type: 0, Piece: i % 3}); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	data, rejects := 0, 0
	for len(p.ctrl) > 0 {
		if m := <-p.ctrl; len(m) > metadataPieceSize {
			data++
		} else {
			rejects++
		}
	}
	if data == 0 || data > 6 {
		t.Fatalf("expected the 3 metadata pieces to be served at most twice, got %d data messages", data)
	}
	if data+rejects != asks {
		t.Fatalf("every request needs an answer: %d data + %d rejects for %d requests", data, rejects, asks)
	}
}

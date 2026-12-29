package torrent

import (
	"bytes"
	"context"
	"crypto/sha1"
	"sort"
	"testing"
	"time"
)

// A peer that answers metadata requests with junk must not be able to keep a magnet from ever
// getting its metadata just because an honest peer supplied the other pieces.
func TestTorrentMetadataIsolatesBadSenderAmongMixedPeers(t *testing.T) {
	const pieces = 4200
	info, err := Encode(map[string]any{
		"name":         "big.bin",
		"piece length": int64(16384),
		"length":       int64(16384 * pieces),
		"pieces":       string(bytes.Repeat([]byte{7}, 20*pieces)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := (len(info) + metadataPieceSize - 1) / metadataPieceSize; n <= maxMetaInflight {
		t.Fatalf("test needs more metadata pieces than one peer is asked for at once, got %d", n)
	}
	save := t.TempDir()
	e := New(Options{DefaultSaveDir: func() string { return save }})
	tr := newTorrent(e, InfoHash(sha1.Sum(info)))

	newFakePeer := func() *peerConn {
		_, cancel := context.WithCancel(context.Background())
		return &peerConn{
			t:            tr,
			cancel:       cancel,
			ctrl:         make(chan []byte, 256),
			done:         make(chan struct{}),
			metaInflight: map[int]time.Time{},
			inflight:     map[blockKey]time.Time{},
			remoteExt:    extHandshake{MetadataSize: len(info), IDs: map[string]int{"ut_metadata": 2}},
			gotExt:       true,
		}
	}
	rogue, honest := newFakePeer(), newFakePeer()
	order := []*peerConn{rogue, honest}
	tr.mu.Lock()
	tr.peers[rogue] = struct{}{}
	tr.peers[honest] = struct{}{}
	tr.mu.Unlock()

	answer := func(p *peerConn, piece int) []byte {
		start := piece * metadataPieceSize
		end := min(start+metadataPieceSize, len(info))
		if p == rogue {
			return bytes.Repeat([]byte("X"), end-start)
		}
		return info[start:end]
	}
	rogueDropped := false
	for round := 0; round < 12; round++ {
		tr.mu.Lock()
		for _, p := range order {
			if _, ok := tr.peers[p]; ok {
				tr.onExtHandshakeLocked(p)
			}
		}
		tr.mu.Unlock()
		for progressed := true; progressed; {
			progressed = false
			for _, p := range order {
				tr.mu.Lock()
				_, connected := tr.peers[p]
				var asked []int
				for i := range p.metaInflight {
					asked = append(asked, i)
				}
				tr.mu.Unlock()
				if !connected {
					continue
				}
				sort.Ints(asked)
				for _, i := range asked {
					progressed = true
					if err := tr.onMetadataMsg(p, metadataMsg{Type: 1, Piece: i, Total: len(info), Data: answer(p, i)}); err != nil {
						if p == honest {
							t.Fatalf("the honest peer was blamed: %v", err)
						}
						rogueDropped = true
						tr.removePeer(p)
						break
					}
				}
			}
		}
		tr.mu.Lock()
		done := tr.info != nil
		tr.mu.Unlock()
		if done {
			if tr.store != nil {
				tr.store.Close()
			}
			return
		}
	}
	t.Fatalf("metadata never arrived although an honest peer had all of it (bad sender dropped: %v)", rogueDropped)
}

func TestTorrentMetadataSingleSourceMovesOnFromSilentPeer(t *testing.T) {
	e := New(Options{})
	tr := newTorrent(e, InfoHash{4, 5, 6})
	newFakePeer := func() *peerConn {
		_, cancel := context.WithCancel(context.Background())
		return &peerConn{
			t:            tr,
			cancel:       cancel,
			ctrl:         make(chan []byte, 32),
			done:         make(chan struct{}),
			metaInflight: map[int]time.Time{},
			inflight:     map[blockKey]time.Time{},
			remoteExt:    extHandshake{MetadataSize: metadataPieceSize * 2, IDs: map[string]int{"ut_metadata": 2}},
			gotExt:       true,
		}
	}
	silent, other := newFakePeer(), newFakePeer()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.peers[silent] = struct{}{}
	tr.peers[other] = struct{}{}
	tr.metaStrict = true
	tr.onExtHandshakeLocked(silent)
	tr.onExtHandshakeLocked(other)
	if len(silent.metaInflight) == 0 || len(other.metaInflight) != 0 {
		t.Fatalf("expected only the first peer to be asked, got %d and %d requests", len(silent.metaInflight), len(other.metaInflight))
	}
	old := time.Now().Add(-metaRequestAge - time.Second)
	tr.metaSoloAt = old
	for i := range tr.metaReq {
		tr.metaReq[i] = old
	}
	tr.onExtHandshakeLocked(other)
	if len(other.metaInflight) == 0 {
		t.Fatal("a peer that never answers kept the metadata fetch to itself")
	}
}

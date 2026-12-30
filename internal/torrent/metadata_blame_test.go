package torrent

import (
	"bytes"
	"context"
	"crypto/sha1"
	"net"
	"strings"
	"testing"
	"time"
)

func TestBuildBEP19URLSingleEscapesFilenames(t *testing.T) {
	mi := &MetaInfo{
		Name:      "My Movie (2026)",
		MultiFile: true,
	}
	fe := FileEntry{Path: []string{"Extras", "Café Scene.mkv"}}
	got, err := buildBEP19URL("https://seed.example.com/files", mi, fe)
	if err != nil {
		t.Fatalf("buildBEP19URL: %v", err)
	}
	if strings.Contains(got, "%25") {
		t.Fatalf("buildBEP19URL double-escaped URL: %q", got)
	}
	if !strings.Contains(got, "My%20Movie") || !strings.Contains(got, "Caf%C3%A9%20Scene.mkv") {
		t.Fatalf("unexpected BEP 19 URL: %q", got)
	}
}

func TestTorrentMetadataRejectsUnsolicitedAndResetsAfterRogueLeaves(t *testing.T) {
	e := New(Options{})
	tr := newTorrent(e, InfoHash{1, 2, 3})

	newFakePeer := func(metaSize int) *peerConn {
		_, cancel := context.WithCancel(context.Background())
		return &peerConn{
			t:            tr,
			cancel:       cancel,
			ctrl:         make(chan []byte, 32),
			done:         make(chan struct{}),
			metaInflight: map[int]time.Time{},
			inflight:     map[blockKey]time.Time{},
			remoteExt:    extHandshake{MetadataSize: metaSize, IDs: map[string]int{"ut_metadata": 2}},
			gotExt:       true,
		}
	}

	rogue := newFakePeer(metadataPieceSize * 2)
	honest := newFakePeer(metadataPieceSize)

	tr.mu.Lock()
	tr.peers[rogue] = struct{}{}
	tr.peers[honest] = struct{}{}
	tr.onExtHandshakeLocked(rogue)
	tr.onExtHandshakeLocked(honest)
	// Clear inflight for piece 0 to simulate an unsolicited data message.
	delete(rogue.metaInflight, 0)
	tr.mu.Unlock()

	if err := tr.onMetadataMsg(rogue, metadataMsg{Type: 1, Piece: 0, Total: metadataPieceSize * 2, Data: bytes.Repeat([]byte("X"), metadataPieceSize)}); err != nil {
		t.Fatalf("unexpected error on unsolicited metadata msg: %v", err)
	}
	tr.mu.Lock()
	if tr.metaGot[0] {
		tr.mu.Unlock()
		t.Fatal("unsolicited metadata piece was accepted")
	}
	// Now request piece 0 from rogue, accept it, then disconnect rogue.
	rogue.metaInflight[0] = time.Now()
	tr.mu.Unlock()

	if err := tr.onMetadataMsg(rogue, metadataMsg{Type: 1, Piece: 0, Total: metadataPieceSize * 2, Data: bytes.Repeat([]byte("X"), metadataPieceSize)}); err != nil {
		t.Fatalf("requested metadata piece failed: %v", err)
	}
	tr.mu.Lock()
	if !tr.metaGot[0] {
		tr.mu.Unlock()
		t.Fatal("requested metadata piece was not stored")
	}
	delete(tr.peers, rogue)
	tr.resetStaleMetadataLocked(time.Now().Add(metaRequestAge + time.Second))
	gotSize := tr.metaSize
	tr.mu.Unlock()

	if gotSize != metadataPieceSize {
		t.Fatalf("after rogue peer left, expected metaSize reset to honest peer's %d, got %d", metadataPieceSize, gotSize)
	}
}

func TestTorrentFinishPieceMultiContributorBlameThreshold(t *testing.T) {
	e := New(Options{})
	tr := newTorrent(e, InfoHash{9, 9, 9})
	tr.info = &MetaInfo{
		Pieces: [][20]byte{sha1.Sum([]byte("good-piece"))},
	}
	_, c1 := context.WithCancel(context.Background())
	_, c2 := context.WithCancel(context.Background())
	pBad := &peerConn{t: tr, cancel: c1, ctrl: make(chan []byte, 8), done: make(chan struct{})}
	pHonest := &peerConn{t: tr, cancel: c2, ctrl: make(chan []byte, 8), done: make(chan struct{})}

	// Three corrupt multi-contributor pieces must NOT immediately disconnect the honest completer
	// at maxPeerHashFaults (threshold is doubled for multi-contributor pieces).
	for i := 0; i < maxPeerHashFaults; i++ {
		tr.mu.Lock()
		tr.verifying[0] = true
		tr.mu.Unlock()
		tr.finishPiece([]*peerConn{pBad, pHonest}, 0, []byte("corrupt-data"))
	}
	select {
	case <-pHonest.done:
		t.Fatal("honest contributor was prematurely disconnected after 3 shared corrupt pieces")
	default:
	}

	// A sole contributor delivering maxPeerHashFaults corrupt pieces IS disconnected.
	_, c3 := context.WithCancel(context.Background())
	connA, connB := net.Pipe()
	t.Cleanup(func() { _ = connA.Close(); _ = connB.Close() })
	pSole := &peerConn{t: tr, conn: connA, cancel: c3, ctrl: make(chan []byte, 8), done: make(chan struct{})}
	for i := 0; i < maxPeerHashFaults; i++ {
		tr.mu.Lock()
		tr.verifying[0] = true
		tr.mu.Unlock()
		tr.finishPiece([]*peerConn{pSole}, 0, []byte("corrupt-data"))
	}
	select {
	case <-pSole.done:
	default:
		t.Fatal("sole corrupt peer was not disconnected at maxPeerHashFaults")
	}
}

// A peer that keeps spoiling metadata it shares with others must not stay connected for ever
// just because it never sends every piece itself.
func TestTorrentMetadataSharedWrongHashDropsTheRepeatSender(t *testing.T) {
	raw := bytes.Repeat([]byte("m"), metadataPieceSize+100)
	e := New(Options{})
	tr := newTorrent(e, InfoHash(sha1.Sum(raw)))

	newFakePeer := func() *peerConn {
		_, cancel := context.WithCancel(context.Background())
		connA, connB := net.Pipe()
		t.Cleanup(func() { _ = connA.Close(); _ = connB.Close() })
		return &peerConn{
			t:            tr,
			conn:         connA,
			cancel:       cancel,
			ctrl:         make(chan []byte, 32),
			done:         make(chan struct{}),
			metaInflight: map[int]time.Time{},
			inflight:     map[blockKey]time.Time{},
			remoteExt:    extHandshake{MetadataSize: len(raw), IDs: map[string]int{"ut_metadata": 2}},
			gotExt:       true,
		}
	}
	closed := func(p *peerConn) bool {
		select {
		case <-p.done:
			return true
		default:
			return false
		}
	}

	rogue := newFakePeer()
	tr.mu.Lock()
	tr.peers[rogue] = struct{}{}
	tr.mu.Unlock()

	for round := 0; round < maxPeerHashFaults; round++ {
		if closed(rogue) {
			t.Fatalf("round %d: the shared sender was dropped before it stood out", round)
		}
		honest := newFakePeer()
		tr.mu.Lock()
		tr.peers[honest] = struct{}{}
		tr.onExtHandshakeLocked(rogue)
		tr.onExtHandshakeLocked(honest)
		clear(rogue.metaInflight)
		clear(honest.metaInflight)
		rogue.metaInflight[0] = time.Now()
		honest.metaInflight[1] = time.Now()
		tr.mu.Unlock()

		if err := tr.onMetadataMsg(rogue, metadataMsg{Type: 1, Piece: 0, Total: len(raw), Data: bytes.Repeat([]byte("X"), metadataPieceSize)}); err != nil {
			t.Fatalf("round %d: first piece: %v", round, err)
		}
		if err := tr.onMetadataMsg(honest, metadataMsg{Type: 1, Piece: 1, Total: len(raw), Data: raw[metadataPieceSize:]}); err != nil {
			t.Fatalf("round %d: the honest peer that completed spoiled metadata was blamed: %v", round, err)
		}
		if closed(honest) {
			t.Fatalf("round %d: an honest peer was dropped after one shared failure", round)
		}
		tr.mu.Lock()
		delete(tr.peers, honest)
		tr.mu.Unlock()
	}
	if !closed(rogue) {
		t.Fatalf("a peer that spoiled shared metadata %d times in a row is still connected", maxPeerHashFaults)
	}
}

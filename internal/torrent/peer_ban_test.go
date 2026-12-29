package torrent

import (
	"context"
	"crypto/sha1"
	"net"
	"net/netip"
	"testing"
	"time"
)

// A peer dropped for sending corrupt pieces on its own must not be let straight back in.
func TestTorrentPeerDroppedForCorruptDataCannotReconnect(t *testing.T) {
	e := New(Options{AllowLocal: true})
	cfg := DefaultConfig()
	cfg.RequireVPN = false
	e.cfg = cfg
	tr := newTorrent(e, InfoHash{3, 1, 4})
	tr.info = &MetaInfo{PieceLength: 16384, TotalLength: 16384, Pieces: [][20]byte{sha1.Sum([]byte("good-piece"))}}
	tr.have = newBitset(1)
	tr.avail = make([]int, 1)
	ctx, cancelRun := context.WithCancel(context.Background())
	t.Cleanup(cancelRun)
	tr.ctx = ctx
	tr.running.Store(true)

	bad := netip.MustParseAddrPort("203.0.113.9:6881")
	_, cancel := context.WithCancel(context.Background())
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	p := &peerConn{t: tr, conn: a, addr: bad, cancel: cancel, ctrl: make(chan []byte, 8), done: make(chan struct{})}
	for i := 0; i < maxPeerHashFaults; i++ {
		tr.mu.Lock()
		tr.verifying[0] = true
		tr.mu.Unlock()
		tr.finishPiece([]*peerConn{p}, 0, []byte("corrupt-data"))
	}
	select {
	case <-p.done:
	default:
		t.Fatal("the corrupt peer was not dropped")
	}

	c, d := net.Pipe()
	t.Cleanup(func() { _ = c.Close(); _ = d.Close() })
	again := netip.AddrPortFrom(bad.Addr(), 40000)
	if tr.addPeer(c, again, handshake{PeerID: [20]byte{9}}, false) {
		t.Fatal("a peer dropped for corrupt data was accepted again")
	}
	tr.mu.Lock()
	tr.known[bad] = &candidate{}
	tr.dialMoreLocked(time.Now(), cfg)
	dialing := tr.dialing
	tr.mu.Unlock()
	if dialing != 0 {
		t.Fatal("a peer dropped for corrupt data was dialed again")
	}
	tr.mu.Lock()
	tr.known[netip.MustParseAddrPort("203.0.113.10:6881")] = &candidate{}
	tr.dialMoreLocked(time.Now(), cfg)
	dialing = tr.dialing
	tr.mu.Unlock()
	if dialing != 1 {
		t.Fatal("an unrelated peer was not dialed")
	}
}

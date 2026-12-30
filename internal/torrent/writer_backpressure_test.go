package torrent

import (
	"context"
	"net"
	"net/netip"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// unitTorrent builds a running torrent with metadata but no network loops.
func unitTorrent(t *testing.T, size, pieceLen int) (*torrent, []byte) {
	t.Helper()
	data, content := buildTorrent(t, "Unit.Show", []testFile{{data: randomBytes(77, size)}}, pieceLen, nil, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	e := New(Options{AllowLocal: true})
	tor := newTorrent(e, mi.InfoHash)
	tor.saveDir = t.TempDir()
	tor.mu.Lock()
	if err := tor.setInfoLocked(mi); err != nil {
		tor.mu.Unlock()
		t.Fatal(err)
	}
	tor.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	tor.ctx, tor.cancel = ctx, cancel
	tor.running.Store(true)
	t.Cleanup(func() {
		cancel()
		tor.mu.Lock()
		peers := make([]*peerConn, 0, len(tor.peers))
		for p := range tor.peers {
			peers = append(peers, p)
		}
		tor.mu.Unlock()
		for _, p := range peers {
			p.close()
		}
		tor.wg.Wait()
		tor.store.Close()
	})
	return tor, content
}

var unitPeerSeq atomic.Uint32

// unitPeer adds an unchoked peer that has every piece; nothing reads its outgoing messages.
func unitPeer(t *testing.T, tor *torrent) *peerConn {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	seq := byte(unitPeerSeq.Add(1))
	var id [20]byte
	id[0] = seq
	ap := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, seq}), 6881)
	p := newPeerConn(tor, a, ap, id, true, true)
	tor.mu.Lock()
	p.have = newBitset(tor.info.NumPieces())
	for i := 0; i < tor.info.NumPieces(); i++ {
		p.have.set(i)
		tor.avail[i]++
	}
	p.haveCount = tor.info.NumPieces()
	p.peerChoking, p.amInterested = false, true
	tor.peers[p] = struct{}{}
	tor.mu.Unlock()
	return p
}

// deliverPiece answers every outstanding request p has for idx, using content as the source.
func deliverPiece(t *testing.T, tor *torrent, p *peerConn, idx int, content []byte) {
	t.Helper()
	if err := sendPiece(tor, p, idx, content); err != nil {
		t.Fatal(err)
	}
}

func sendPiece(tor *torrent, p *peerConn, idx int, content []byte) error {
	tor.mu.Lock()
	var keys []blockKey
	for k := range p.inflight {
		if k.idx == idx {
			keys = append(keys, k)
		}
	}
	pieceLen := tor.info.PieceLength
	tor.mu.Unlock()
	for _, k := range keys {
		off := int64(k.idx)*pieceLen + int64(k.begin)
		n := tor.blockLen(k.idx, k.begin/BlockSize)
		if err := tor.onBlock(p, k.idx, k.begin, content[off:off+int64(n)]); err != nil {
			return err
		}
	}
	return nil
}

func inflightPieces(tor *torrent, p *peerConn) map[int]bool {
	tor.mu.Lock()
	defer tor.mu.Unlock()
	out := map[int]bool{}
	for k := range p.inflight {
		out[k.idx] = true
	}
	return out
}

func TestTorrentPiecesWaitingForDiskCountTowardMemoryBudget(t *testing.T) {
	const pieceLen = 2 * BlockSize
	tor, content := unitTorrent(t, 8*pieceLen, pieceLen)
	tor.partialLimit = 2 * pieceLen
	p := unitPeer(t, tor)

	tor.mu.Lock()
	tor.fillRequestsLocked(p)
	tor.mu.Unlock()
	first := inflightPieces(tor, p)
	if len(first) != 2 {
		t.Fatalf("budget of two pieces must allow exactly two pieces in flight, got %v", first)
	}

	done := make(chan error, 1)
	go func() {
		var err error
		for idx := range first {
			if err == nil {
				err = sendPiece(tor, p, idx, content)
			}
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("receiving a finished piece must not wait for the disk")
	}

	tor.mu.Lock()
	queued, partial, held := len(tor.writeQ), len(tor.partial), tor.partialBytesLocked()
	inflight := len(p.inflight)
	tor.mu.Unlock()
	if queued != 2 || partial != 0 || inflight != 0 {
		t.Fatalf("finished pieces must wait in the writer queue: queued=%d partial=%d inflight=%d", queued, partial, inflight)
	}
	if held > tor.partialLimit {
		t.Fatalf("memory held %d exceeds the budget %d", held, tor.partialLimit)
	}
	if fi, err := os.Stat(tor.store.paths[0]); err == nil && fi.Size() > 0 {
		t.Fatal("nothing may reach the disk before the writer runs")
	}

	tor.wg.Add(1)
	go tor.writeLoop(tor.ctx)
	waitFor(t, 5*time.Second, "writer to store the queued pieces", func() bool {
		tor.mu.Lock()
		defer tor.mu.Unlock()
		return tor.haveCount == 2 && len(tor.verifying) == 0
	})
	waitFor(t, 5*time.Second, "freed budget to be handed back to the peer", func() bool {
		return len(inflightPieces(tor, p)) == 2
	})
	tor.mu.Lock()
	held = tor.partialBytesLocked()
	tor.mu.Unlock()
	if held > tor.partialLimit {
		t.Fatalf("memory held %d exceeds the budget %d", held, tor.partialLimit)
	}
}

func TestTorrentHashFailureRedispatchesToOtherPeers(t *testing.T) {
	const pieceLen = 2 * BlockSize
	tor, content := unitTorrent(t, pieceLen, pieceLen)
	bad := unitPeer(t, tor)
	tor.mu.Lock()
	tor.fillRequestsLocked(bad)
	tor.mu.Unlock()
	if !inflightPieces(tor, bad)[0] {
		t.Fatal("the first peer must be asked for the only piece")
	}
	good := unitPeer(t, tor)

	corrupt := append([]byte(nil), content...)
	corrupt[0] ^= 0xff
	deliverPiece(t, tor, bad, 0, corrupt)
	if n := len(inflightPieces(tor, good)); n != 0 {
		t.Fatalf("the piece is complete and verifying; the other peer has nothing to fetch yet, got %d", n)
	}

	tor.wg.Add(1)
	go tor.writeLoop(tor.ctx)
	waitFor(t, 5*time.Second, "failed piece to be requested again", func() bool {
		return inflightPieces(tor, good)[0]
	})
	tor.mu.Lock()
	faults, have := bad.hashFaults, tor.haveCount
	tor.mu.Unlock()
	if faults != 1 || have != 0 {
		t.Fatalf("a corrupt piece must count against its peer and stay missing: faults=%d have=%d", faults, have)
	}

	deliverPiece(t, tor, good, 0, content)
	waitFor(t, 5*time.Second, "good copy to be stored", func() bool {
		tor.mu.Lock()
		defer tor.mu.Unlock()
		return tor.haveCount == 1
	})
}

func TestTorrentDisconnectRedispatchesRequests(t *testing.T) {
	const pieceLen = 2 * BlockSize
	tor, _ := unitTorrent(t, pieceLen, pieceLen)
	first := unitPeer(t, tor)
	tor.mu.Lock()
	tor.fillRequestsLocked(first)
	tor.mu.Unlock()
	second := unitPeer(t, tor)
	if len(inflightPieces(tor, second)) != 0 {
		t.Fatal("second peer must start with no requests")
	}
	first.close()
	tor.removePeer(first)
	if !inflightPieces(tor, second)[0] {
		t.Fatal("blocks held by a peer that left must go to the remaining peers at once")
	}
}

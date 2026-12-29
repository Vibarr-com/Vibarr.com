package torrent

import (
	"context"
	"net"
	"net/netip"
	"testing"
)

func newSeekTestTorrent(t *testing.T, pieceLen int64, n int) (*torrent, *peerConn) {
	t.Helper()
	e := New(Options{AllowLocal: true})
	tor := newTorrent(e, InfoHash{7})
	ctx, cancel := context.WithCancel(context.Background())
	tor.ctx, tor.cancel = ctx, cancel
	tor.running.Store(true)
	t.Cleanup(cancel)
	tor.stream = newStreamState(newMemPieceCache(), -1, 0, 0)
	mi := &MetaInfo{InfoHash: tor.hash, Name: "movie.mkv", PieceLength: pieceLen, Pieces: make([][20]byte, n),
		Files: []FileEntry{{Path: []string{"movie.mkv"}, Length: int64(n) * pieceLen}}, TotalLength: int64(n) * pieceLen}

	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	p := newPeerConn(tor, a, netip.MustParseAddrPort("127.0.1.9:6881"), [20]byte{9}, true, true)
	t.Cleanup(p.close)
	go func() {
		for {
			select {
			case <-p.ctrl:
			case <-ctx.Done():
				return
			}
		}
	}()

	tor.mu.Lock()
	defer tor.mu.Unlock()
	if err := tor.setInfoLocked(mi); err != nil {
		t.Fatal(err)
	}
	for i := range tor.stream.pinned {
		tor.have.set(i)
	}
	p.have = newBitset(n)
	for i := 0; i < n; i++ {
		p.have.set(i)
	}
	p.haveCount = n
	p.peerChoking, p.amInterested = false, true
	tor.peers[p] = struct{}{}
	return tor, p
}

func TestStreamSeeksDoNotStarvePlayheadPiece(t *testing.T) {
	const pieceLen = 16 << 20
	tor, p := newSeekTestTorrent(t, pieceLen, 40)

	block := make([]byte, BlockSize)
	deliver := func() {
		tor.mu.Lock()
		keys := make([]blockKey, 0, len(p.inflight))
		for k := range p.inflight {
			keys = append(keys, k)
		}
		tor.mu.Unlock()
		for _, k := range keys {
			if err := tor.onBlock(p, k.idx, k.begin, block); err != nil {
				t.Fatal(err)
			}
		}
	}

	for _, target := range []int{5, 10, 15, 20, 25, 30, 12} {
		tor.advancePlayhead(target)
		deliver()
		tor.mu.Lock()
		_, started := tor.partial[target]
		held := tor.partialBytesLocked()
		limit := tor.partialLimit
		for k := range p.inflight {
			if tor.partial[k.idx] == nil {
				t.Errorf("after seeking to piece %d a request for dropped piece %d is still outstanding", target, k.idx)
			}
		}
		tor.mu.Unlock()
		if !started {
			t.Fatalf("after seeking to piece %d the playhead piece did not start (%d MiB held by earlier pieces)", target, held>>20)
		}
		if held > limit {
			t.Fatalf("after seeking to piece %d %d MiB are held, over the %d MiB limit", target, held>>20, limit>>20)
		}
	}
}

func TestStreamSeekKeepsHalfFetchedPiecesWhileMemoryAllows(t *testing.T) {
	const pieceLen = 1 << 20
	tor, p := newSeekTestTorrent(t, pieceLen, 80)

	tor.advancePlayhead(10)
	tor.mu.Lock()
	inflight := len(p.inflight)
	tor.mu.Unlock()
	if inflight == 0 {
		t.Fatal("no requests after the first seek")
	}
	if err := tor.onBlock(p, 10, 0, make([]byte, BlockSize)); err != nil {
		t.Fatal(err)
	}
	tor.advancePlayhead(50)
	tor.mu.Lock()
	_, kept := tor.partial[10]
	tor.mu.Unlock()
	if !kept {
		t.Fatal("a half-fetched piece was dropped although the memory limit was not reached")
	}
}

func TestStreamSeekDropsHalfFetchedPieceAlreadyStored(t *testing.T) {
	const pieceLen = 1 << 20
	tor, p := newSeekTestTorrent(t, pieceLen, 80)

	tor.advancePlayhead(10)
	tor.mu.Lock()
	if tor.partial[10] == nil {
		tor.mu.Unlock()
		t.Fatal("piece 10 did not start")
	}
	tor.have.set(10) // stored from another source while peers were still sending it
	tor.mu.Unlock()

	tor.advancePlayhead(11)
	tor.mu.Lock()
	defer tor.mu.Unlock()
	if _, still := tor.partial[10]; still {
		t.Fatal("the half-fetched copy of a piece that is already stored stayed in memory")
	}
	for k := range p.inflight {
		if k.idx == 10 {
			t.Fatal("a request for a piece that is already stored is still outstanding")
		}
	}
}

func TestStreamPiecesWaitingToBeStoredCountTowardMemoryLimit(t *testing.T) {
	const pieceLen = 1 << 20
	tor, p := newSeekTestTorrent(t, pieceLen, 80)
	tor.mu.Lock()
	tor.partialLimit = 4 * pieceLen
	tor.mu.Unlock()

	// Nothing stores finished pieces in this test, so each one stays in memory.
	tor.advancePlayhead(10)
	block := make([]byte, BlockSize)
	var worst int64
	for i := 0; i < 2000; i++ {
		tor.mu.Lock()
		keys := make([]blockKey, 0, len(p.inflight))
		for k := range p.inflight {
			keys = append(keys, k)
		}
		if held := tor.partialBytesLocked(); held > worst {
			worst = held
		}
		tor.mu.Unlock()
		if len(keys) == 0 {
			break
		}
		for _, k := range keys {
			if err := tor.onBlock(p, k.idx, k.begin, block); err != nil {
				t.Fatal(err)
			}
		}
	}
	if worst > 4*pieceLen {
		t.Fatalf("%d MiB of pieces held in memory, over the %d MiB limit", worst>>20, 4)
	}
	if worst == 0 {
		t.Fatal("nothing was requested")
	}
}

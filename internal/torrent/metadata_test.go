package torrent

import (
	"context"
	"crypto/sha1"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// fakeInfoDict returns a bencoded info dictionary larger than one metadata piece.
func fakeInfoDict(t *testing.T) ([]byte, InfoHash) {
	t.Helper()
	const pieces = 2000
	raw, err := Encode(map[string]any{
		"name": "Magnet.Unit", "piece length": int64(BlockSize),
		"length": int64(pieces * BlockSize), "pieces": string(make([]byte, 20*pieces)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw, InfoHash(sha1.Sum(raw))
}

// magnetTorrent is a running torrent that has no metadata yet and no network loops.
func magnetTorrent(t *testing.T, opts Options, hash InfoHash) *torrent {
	t.Helper()
	opts.AllowLocal = true
	e := New(opts)
	tor := newTorrent(e, hash)
	tor.saveDir = t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	tor.ctx, tor.cancel = ctx, cancel
	tor.running.Store(true)
	t.Cleanup(cancel)
	return tor
}

func metaPeer(t *testing.T, tor *torrent, size int) *peerConn {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	seq := byte(unitPeerSeq.Add(1))
	var id [20]byte
	id[0] = seq
	p := newPeerConn(tor, a, netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 1, seq}), 6881), id, true, true)
	tor.mu.Lock()
	p.remoteExt = extHandshake{IDs: map[string]int{"ut_metadata": 3}, MetadataSize: size}
	p.gotExt = true
	tor.peers[p] = struct{}{}
	tor.onExtHandshakeLocked(p)
	tor.mu.Unlock()
	t.Cleanup(p.close)
	return p
}

func metaSize(tor *torrent) int {
	tor.mu.Lock()
	defer tor.mu.Unlock()
	return tor.metaSize
}

func TestTorrentMetadataSizeIsCapped(t *testing.T) {
	_, hash := fakeInfoDict(t)
	tor := magnetTorrent(t, Options{}, hash)
	metaPeer(t, tor, maxMetadataBytes+1)
	if got := metaSize(tor); got != 0 {
		t.Fatalf("an oversized metadata offer must be ignored, got size %d", got)
	}
	metaPeer(t, tor, maxMetadataBytes)
	if got := metaSize(tor); got != maxMetadataBytes {
		t.Fatalf("a metadata offer at the cap must be accepted, got size %d", got)
	}
}

func TestTorrentMetadataSizeResetsWhenItsPeersLeave(t *testing.T) {
	raw, hash := fakeInfoDict(t)
	tor := magnetTorrent(t, Options{}, hash)
	liar := metaPeer(t, tor, 999)
	honest := metaPeer(t, tor, len(raw))
	if got := metaSize(tor); got != 999 {
		t.Fatalf("the first advertised size is adopted, got %d", got)
	}
	liar.close()
	tor.removePeer(liar)
	if got := metaSize(tor); got != len(raw) {
		t.Fatalf("size must switch to a remaining peer's offer, got %d", got)
	}
	tor.mu.Lock()
	asked := len(honest.metaInflight)
	tor.mu.Unlock()
	if asked == 0 {
		t.Fatal("the remaining peer must be asked for metadata at once")
	}
}

func TestTorrentMetadataSizeKeptOnceProgressIsMade(t *testing.T) {
	raw, hash := fakeInfoDict(t)
	tor := magnetTorrent(t, Options{}, hash)
	first := metaPeer(t, tor, len(raw))
	metaPeer(t, tor, len(raw)+1)
	if err := tor.onMetadataMsg(first, metadataMsg{Type: 1, Piece: 0, Total: len(raw), Data: raw[:metadataPieceSize]}); err != nil {
		t.Fatal(err)
	}
	first.close()
	tor.removePeer(first)
	if got := metaSize(tor); got != len(raw) {
		t.Fatalf("received metadata must not be thrown away, got size %d", got)
	}
}

func TestTorrentMetadataStallFailsAfterTimeout(t *testing.T) {
	raw, hash := fakeInfoDict(t)
	tor := magnetTorrent(t, Options{MetadataTimeout: time.Minute}, hash)
	cfg := DefaultConfig()
	t0 := time.Now()

	if tor.tick(t0.Add(-50*time.Second), cfg) {
		t.Fatal("a fresh magnet must not fail")
	}
	p := metaPeer(t, tor, len(raw))
	if err := tor.onMetadataMsg(p, metadataMsg{Type: 1, Piece: 0, Total: len(raw), Data: raw[:metadataPieceSize]}); err != nil {
		t.Fatal(err)
	}
	if tor.tick(t0.Add(30*time.Second), cfg) {
		t.Fatal("metadata progress must restart the stall clock")
	}

	tor.mu.Lock()
	tor.vpnBlocked = true
	tor.mu.Unlock()
	if tor.tick(t0.Add(10*time.Minute), cfg) {
		t.Fatal("time spent waiting for the VPN must not count as a stall")
	}
	tor.mu.Lock()
	tor.vpnBlocked = false
	tor.mu.Unlock()
	if tor.tick(t0.Add(10*time.Minute+30*time.Second), cfg) {
		t.Fatal("the stall clock must restart after the VPN returns")
	}
	if !tor.tick(t0.Add(11*time.Minute+time.Second), cfg) {
		t.Fatal("a magnet with no metadata progress past the timeout must stop")
	}
	tor.mu.Lock()
	state, msg := tor.stateLocked(), tor.errMsg
	tor.mu.Unlock()
	if state != "error" || !strings.Contains(msg, "metadata") || strings.HasPrefix(msg, "could not") {
		t.Fatalf("a stalled magnet must fail as a release problem: state=%q err=%q", state, msg)
	}
}

func TestTorrentDeadMagnetFailsThroughEngine(t *testing.T) {
	_, hash := fakeInfoDict(t)
	e := newTestEngineWith(t, func(o *Options) { o.MetadataTimeout = 300 * time.Millisecond }, nil)
	if _, err := e.AddMagnet("magnet:?xt=urn:btih:"+hash.Hex(), AddOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "dead magnet to fail", func() bool {
		return mustStatus(t, e, hash.Hex()).State == "error"
	})
	if s := mustStatus(t, e, hash.Hex()); s.Peers != 0 || !strings.Contains(s.Error, "metadata") {
		t.Fatalf("unexpected status after the metadata timeout: %+v", s)
	}
}

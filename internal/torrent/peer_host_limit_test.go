package torrent

import (
	"context"
	"net"
	"net/netip"
	"strconv"
	"testing"
)

// One host must not be able to take every peer slot of a torrent.
func TestTorrentOneHostCannotFillEveryPeerSlot(t *testing.T) {
	e := New(Options{})
	cfg := DefaultConfig()
	cfg.RequireVPN = false
	e.cfg = cfg
	tr := newTorrent(e, InfoHash{7, 7, 7})
	ctx, cancel := context.WithCancel(context.Background())
	tr.ctx = ctx
	tr.running.Store(true)
	t.Cleanup(func() {
		cancel()
		tr.mu.Lock()
		peers := make([]*peerConn, 0, len(tr.peers))
		for p := range tr.peers {
			peers = append(peers, p)
		}
		tr.mu.Unlock()
		for _, p := range peers {
			p.close()
		}
		tr.wg.Wait()
	})
	add := func(addr string, id byte) bool {
		a, b := net.Pipe()
		t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
		ok := tr.addPeer(a, netip.MustParseAddrPort(addr), handshake{PeerID: [20]byte{id}}, false)
		if !ok {
			_ = a.Close()
		}
		return ok
	}
	accepted := 0
	for i := 0; i < cfg.MaxPeersPerTorrent; i++ {
		if add("203.0.113.9:"+strconv.Itoa(20000+i), byte(i+1)) {
			accepted++
		}
	}
	if accepted > maxPeersPerHost {
		t.Fatalf("one host holds %d of %d peer slots", accepted, cfg.MaxPeersPerTorrent)
	}
	for i := 0; i < maxPeersPerHost+2; i++ {
		if add("[2001:db8:1:2::"+strconv.Itoa(i+1)+"]:6881", byte(100+i)) != (i < maxPeersPerHost) {
			t.Fatalf("connection %d from one IPv6 network was handled wrongly", i)
		}
	}
	if !add("198.51.100.4:6881", 200) {
		t.Fatal("a peer from another host was refused")
	}
}

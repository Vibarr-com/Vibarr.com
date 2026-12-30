package torrent

import (
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Flushing piece data for the periodic state save can take seconds on a slow disk. It must not
// hold up the engine's tick, which is what notices a VPN that went down.
func TestTorrentSlowFlushDoesNotDelayVPNCheck(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	var entered atomic.Int32
	orig := syncFile
	syncFile = func(f *os.File) error {
		entered.Add(1)
		<-release
		return orig(f)
	}
	t.Cleanup(func() { syncFile = orig })

	const pieceLen = 32 << 10
	data, content := buildTorrent(t, "slow.bin", []testFile{{data: randomBytes(41, 3*pieceLen)}}, pieceLen, nil, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, nil)
	defer unblock()
	if _, err := e.AddTorrentBytes(data, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	hash := mi.InfoHash.Hex()
	tr := e.lookup(mi.InfoHash)
	tr.finishPiece(nil, 0, content[:pieceLen])
	e.saveMu.Lock()
	e.lastSave = time.Time{}
	e.saveMu.Unlock()
	e.markDirty()
	waitFor(t, 5*time.Second, "the periodic save to start flushing", func() bool { return entered.Load() > 0 })

	e.vpn.Store(false)
	waitFor(t, 4*time.Second, "the engine to notice the VPN went down during a slow flush", func() bool {
		return mustStatus(t, e, hash).VPNBlocked
	})
}

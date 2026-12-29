package torrent

import (
	"context"
	"net/netip"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// newTestEngineWith is newTestEngine with a hook to adjust the engine options.
func newTestEngineWith(t *testing.T, mutateOpts func(*Options), mutateCfg func(*EngineConfig)) *testEngine {
	t.Helper()
	dir := t.TempDir()
	vpn := &atomic.Bool{}
	vpn.Store(true)
	save := filepath.Join(dir, "save")
	opts := Options{
		ConfigDir:      filepath.Join(dir, "config"),
		DefaultSaveDir: func() string { return save },
		VPNCheck: func(context.Context) (bool, string) {
			if vpn.Load() {
				return true, ""
			}
			return false, "test VPN is down"
		},
		AllowLocal:   true,
		ListenHost:   "127.0.0.1",
		TickInterval: 50 * time.Millisecond,
	}
	if mutateOpts != nil {
		mutateOpts(&opts)
	}
	e := New(opts)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.ListenPort = 0
	if mutateCfg != nil {
		mutateCfg(&cfg)
	}
	if err := e.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = e.Shutdown(ctx)
	})
	return &testEngine{Engine: e, save: save, vpn: vpn}
}

type completionLog struct {
	mu     sync.Mutex
	hashes []string
}

func (c *completionLog) add(h string) {
	c.mu.Lock()
	c.hashes = append(c.hashes, h)
	c.mu.Unlock()
}

func (c *completionLog) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.hashes...)
}

func TestTorrentOnCompletedFiresOnceWhenDownloadFinishes(t *testing.T) {
	mt := newMockTracker(t)
	files := testFiles()
	data, _ := buildTorrent(t, "Hook.Show", files, 32<<10, []string{mt.url()}, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	hash := mi.InfoHash.Hex()

	var seeded, leeched completionLog
	seeder := newTestEngineWith(t, func(o *Options) { o.OnCompleted = seeded.add }, func(c *EngineConfig) { c.DefaultSeedRatio = 0 })
	placeSeedFiles(t, seeder.save, hash, "Hook.Show", files)
	if _, err := seeder.AddTorrentBytes(data, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "seeder to verify its files", func() bool { return mustStatus(t, seeder, hash).State == "seeding" })
	waitFor(t, 5*time.Second, "check to report completion", func() bool { return len(seeded.snapshot()) == 1 })

	leecher := newTestEngineWith(t, func(o *Options) { o.OnCompleted = leeched.add }, func(c *EngineConfig) { c.DefaultSeedRatio = 0 })
	if _, err := leecher.AddTorrentBytes(data, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "completion callback", func() bool { return len(leeched.snapshot()) > 0 })
	if !mustStatus(t, leecher, hash).Complete {
		t.Fatal("the callback must fire only once every piece is on disk")
	}
	checkFilesMatch(t, leecher.save, hash, "Hook.Show", files)

	if err := leecher.Recheck(hash); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "recheck", func() bool {
		s := mustStatus(t, leecher, hash)
		return s.State == "seeding" && s.Complete
	})
	time.Sleep(200 * time.Millisecond)
	if got := leeched.snapshot(); len(got) != 1 || got[0] != hash {
		t.Fatalf("callback must fire exactly once with the info hash, got %v", got)
	}
	if got := seeded.snapshot(); len(got) != 1 || got[0] != hash {
		t.Fatalf("seeder callback must fire exactly once, got %v", got)
	}
}

func TestTorrentKnownPeersEvictWorstWhenFull(t *testing.T) {
	_, hash := fakeInfoDict(t)
	tor := magnetTorrent(t, Options{}, hash)
	addr := func(i int) netip.AddrPort {
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte{198, 51, byte(i >> 8), byte(i)}), 6881)
	}
	base := time.Now().Add(-time.Hour)
	tor.mu.Lock()
	for i := 0; i < maxKnownPeers; i++ {
		tor.known[addr(i)] = &candidate{added: base.Add(time.Duration(i) * time.Second)}
	}
	tor.known[addr(500)].fails = 7
	tor.known[addr(600)].fails = 9
	tor.mu.Unlock()

	connected := metaPeer(t, tor, 0)
	tor.mu.Lock()
	delete(tor.peers, connected)
	connected.addr = addr(600)
	tor.peers[connected] = struct{}{}

	fresh := netip.MustParseAddrPort("203.0.113.9:51413")
	tor.addCandidateLocked(fresh)
	_, gotFresh := tor.known[fresh]
	_, kept600 := tor.known[addr(600)]
	_, kept500 := tor.known[addr(500)]
	size := len(tor.known)
	tor.mu.Unlock()
	if !gotFresh || size != maxKnownPeers {
		t.Fatalf("a full list must still take new peers: fresh=%v size=%d", gotFresh, size)
	}
	if !kept600 || kept500 {
		t.Fatalf("the most-failed unconnected address must go first: kept600=%v kept500=%v", kept600, kept500)
	}

	second := netip.MustParseAddrPort("203.0.113.10:51413")
	tor.mu.Lock()
	tor.addCandidateLocked(second)
	_, gotSecond := tor.known[second]
	_, keptOldest := tor.known[addr(0)]
	size = len(tor.known)
	tor.mu.Unlock()
	if !gotSecond || keptOldest || size != maxKnownPeers {
		t.Fatalf("with equal failures the oldest address must go: second=%v keptOldest=%v size=%d", gotSecond, keptOldest, size)
	}
}

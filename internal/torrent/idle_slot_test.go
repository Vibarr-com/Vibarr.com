package torrent

import (
	"testing"
	"time"
)

func shortIdleSlots(t *testing.T, d time.Duration) {
	t.Helper()
	old := idleSlotAfter
	idleSlotAfter = d
	t.Cleanup(func() { idleSlotAfter = old })
}

func oneSlot(c *EngineConfig) {
	c.MaxActiveDownloads = 1
	c.DefaultSeedRatio, c.DefaultSeedMinutes = 0, 0
}

// addDead adds a torrent nobody has.
func addDead(t *testing.T, e *testEngine, name string) string {
	t.Helper()
	data, _ := buildTorrent(t, name, []testFile{{data: randomBytes(uint64(len(name)), 70000)}}, 32<<10, nil, false)
	st, err := e.AddTorrentBytes(data, AddOptions{Title: name})
	if err != nil {
		t.Fatal(err)
	}
	return st.InfoHash
}

func TestWaitingTorrentGetsTheSlotOfOneWithoutSeeds(t *testing.T) {
	shortIdleSlots(t, 300*time.Millisecond)
	mt := newMockTracker(t)
	files := testFiles()
	data, _ := buildTorrent(t, "Live.Show", files, 32<<10, []string{mt.url()}, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	hash := mi.InfoHash.Hex()
	seeder := newTestEngine(t, func(c *EngineConfig) { c.DefaultSeedRatio, c.DefaultSeedMinutes = 0, 0 })
	placeSeedFiles(t, seeder.save, hash, "Live.Show", files)
	if _, err := seeder.AddTorrentBytes(data, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the seeder", func() bool {
		return mustStatus(t, seeder, hash).State == "seeding" && mt.announcesFrom(seeder.peerID) > 0
	})

	e := newTestEngine(t, oneSlot)
	dead := addDead(t, e, "Dead.Movie.mkv")
	if _, err := e.AddTorrentBytes(data, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	if s := mustStatus(t, e, hash).State; s != "queued" {
		t.Fatalf("the second torrent starts as %q, want queued", s)
	}
	waitFor(t, 20*time.Second, "the waiting torrent to finish", func() bool { return mustStatus(t, e, hash).Complete })
	waitFor(t, 5*time.Second, "the other torrent to run again", func() bool { return mustStatus(t, e, dead).State == "downloading" })
}

// Several torrents without seeds take turns, so one that gets a seed later is found.
func TestTorrentsWithoutSeedsTakeTurns(t *testing.T) {
	shortIdleSlots(t, 200*time.Millisecond)
	e := newTestEngine(t, oneSlot)
	waiting := map[string]bool{addDead(t, e, "a.mkv"): true, addDead(t, e, "bb.mkv"): true, addDead(t, e, "ccc.mkv"): true}
	waitFor(t, 15*time.Second, "every torrent to get a turn", func() bool {
		for _, s := range e.List() {
			if s.State == "downloading" {
				delete(waiting, s.InfoHash)
			}
		}
		return len(waiting) == 0
	})
	// With nobody waiting the last one keeps its slot.
	for _, s := range e.List() {
		if s.State == "queued" {
			if err := e.Remove(s.InfoHash, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	for range 20 {
		if l := e.List(); len(l) != 1 || l[0].State != "downloading" {
			t.Fatalf("a torrent nobody waits for lost its slot: %+v", l)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Time held by the VPN does not count as time without data.
func TestTorrentHeldByTheVPNKeepsItsSlot(t *testing.T) {
	shortIdleSlots(t, 200*time.Millisecond)
	e := newTestEngine(t, oneSlot)
	e.vpn.Store(false)
	first := addDead(t, e, "a.mkv")
	second := addDead(t, e, "bb.mkv")
	for range 20 {
		if a, b := mustStatus(t, e, first).State, mustStatus(t, e, second).State; a != "downloading" || b != "queued" {
			t.Fatalf("states %q and %q, want downloading and queued", a, b)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

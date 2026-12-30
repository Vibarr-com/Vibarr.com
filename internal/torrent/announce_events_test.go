package torrent

import (
	"testing"
	"time"
)

// A torrent that already had every piece when it started must not tell the tracker it
// "completed" a download again.
func TestTorrentSeedingFromStartSendsNoCompletedEvent(t *testing.T) {
	mt := newMockTracker(t)
	files := testFiles()
	data, _ := buildTorrent(t, "Already.Here", files, 32<<10, []string{mt.url()}, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	hash := mi.InfoHash.Hex()
	seeder := newTestEngine(t, func(c *EngineConfig) { c.DefaultSeedRatio = 0; c.DefaultSeedMinutes = 0 })
	placeSeedFiles(t, seeder.save, hash, "Already.Here", files)
	if _, err := seeder.AddTorrentBytes(data, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the started announce", func() bool { return mt.sawEvent("started", seeder.peerID) })
	if s := mustStatus(t, seeder, hash); s.State != "seeding" {
		t.Fatalf("expected the torrent to seed its existing files, got %q", s.State)
	}
	before := mt.announcesFrom(seeder.peerID)
	tr := seeder.lookup(mi.InfoHash)
	waitFor(t, 10*time.Second, "a second announce", func() bool {
		tr.signal()
		return mt.announcesFrom(seeder.peerID) > before
	})
	if mt.sawEvent("completed", seeder.peerID) {
		t.Fatal("a torrent that was complete when it started announced a completed download")
	}
}

package torrent

import (
	"context"
	"net/url"
	"slices"
	"testing"
	"time"
)

// Metadata fetched from peers names no trackers, so without those of the magnet link a kept
// stream would never find a peer again.
func TestStreamFromAMagnetHandsOverItsTrackers(t *testing.T) {
	mt := newMockTracker(t)
	content := randomBytes(21, 200_000)
	data, _ := buildTorrent(t, "Magnet.Movie.mkv", []testFile{{data: content}}, 32<<10, []string{mt.url()}, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	hash := mi.InfoHash.Hex()
	seeder := newTestEngine(t, func(c *EngineConfig) { c.DefaultSeedRatio, c.DefaultSeedMinutes = 0, 0 })
	if _, err := seeder.ImportSeededPieces(mi, AddOptions{}, func(i int) ([]byte, bool) {
		lo := i * (32 << 10)
		return content[lo:min(lo+(32<<10), len(content))], true
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the seeder", func() bool {
		return mustStatus(t, seeder, hash).State == "seeding" && mt.announcesFrom(seeder.peerID) > 0
	})

	viewer := newTestEngine(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sess, err := viewer.OpenStream(ctx, StreamOptions{
		MagnetURI: "magnet:?xt=urn:btih:" + hash + "&tr=" + url.QueryEscape(mt.url()),
		Cache:     newMemPieceCache(), MetadataTimeout: 15 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	kept := sess.MetaInfo()
	if !slices.Contains(kept.Trackers, mt.url()) {
		t.Fatalf("trackers handed over = %v, want %s", kept.Trackers, mt.url())
	}
	if kept.InfoHash != mi.InfoHash || kept.TotalLength != mi.TotalLength {
		t.Fatalf("metadata changed: %+v", kept)
	}
}

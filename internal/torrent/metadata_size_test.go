package torrent

import (
	"testing"
	"time"
)

// A peer that offers a metadata size and then never delivers must not keep a magnet from
// asking peers that offer another size, whether it stays silent, refuses or answers nonsense.
func TestTorrentMetadataMovesOnFromUselessSize(t *testing.T) {
	raw, hash := fakeInfoDict(t)
	for name, reply := range map[string]*metadataMsg{
		"silent":     nil,
		"refuses":    {Type: 2},
		"wrong size": {Type: 1, Total: 5, Data: []byte("xxxxx")},
	} {
		t.Run(name, func(t *testing.T) {
			tor := magnetTorrent(t, Options{MetadataTimeout: 15 * time.Minute}, hash)
			start := time.Now()
			tor.tick(start, DefaultConfig())
			useless := metaPeer(t, tor, 999)
			good := metaPeer(t, tor, len(raw))
			if reply != nil {
				if err := tor.onMetadataMsg(useless, *reply); err != nil {
					t.Fatal(err)
				}
			}
			tor.mu.Lock()
			for i := range useless.metaInflight {
				useless.metaInflight[i] = start.Add(-metaRequestAge - time.Second)
			}
			tor.mu.Unlock()
			for range 2 {
				tor.tick(time.Now(), DefaultConfig())
			}
			tor.mu.Lock()
			size, asked := tor.metaSize, len(good.metaInflight)
			tor.mu.Unlock()
			if size != len(raw) || asked == 0 {
				t.Fatalf("still expecting %d bytes of metadata, want %d; the good peer was asked for %d pieces", size, len(raw), asked)
			}
		})
	}
}

// With several useless sizes on offer, each one gets a turn.
func TestTorrentMetadataTriesEveryOfferedSize(t *testing.T) {
	_, hash := fakeInfoDict(t)
	tor := magnetTorrent(t, Options{}, hash)
	sizes := []int{999, 1999, 2999}
	for _, size := range sizes {
		metaPeer(t, tor, size)
	}
	tor.mu.Lock()
	defer tor.mu.Unlock()
	seen := map[int]bool{}
	for turn := 0; turn < len(sizes); turn++ {
		seen[tor.metaSize] = true
		for p := range tor.peers {
			if p.remoteExt.MetadataSize == tor.metaSize {
				tor.metaSilentLocked(p)
			}
		}
		tor.resetStaleMetadataLocked(time.Now())
	}
	if len(seen) != len(sizes) {
		t.Fatalf("only the sizes %v were tried", seen)
	}
	current := tor.metaSize
	tor.resetStaleMetadataLocked(time.Now())
	if tor.metaSize != current {
		t.Fatal("a size that is still being asked for was dropped")
	}
}

// A slow peer that is the only source keeps its outstanding requests.
func TestTorrentMetadataKeepsTheOnlySource(t *testing.T) {
	raw, hash := fakeInfoDict(t)
	tor := magnetTorrent(t, Options{}, hash)
	slow := metaPeer(t, tor, len(raw))
	tor.mu.Lock()
	defer tor.mu.Unlock()
	tor.metaSilentLocked(slow)
	before := len(slow.metaInflight)
	tor.resetStaleMetadataLocked(time.Now())
	if tor.metaSize != len(raw) || before == 0 || len(slow.metaInflight) != before {
		t.Fatalf("size %d, %d requests left of %d", tor.metaSize, len(slow.metaInflight), before)
	}
}

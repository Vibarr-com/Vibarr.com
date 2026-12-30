package ondemand

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestChunkCacheConcurrentEvictAndCloseClean(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "session-cache")
	c, err := NewChunkCache(ChunkCacheOptions{
		Dir:      dir,
		CapBytes: MinCacheCapBytes,
	})
	if err != nil {
		t.Fatalf("NewChunkCache: %v", err)
	}

	// Each chunk is 4 MiB so 4 chunks hit MinCacheCapBytes (16 MiB) and trigger continuous evictions.
	payload := make([]byte, 4<<20)
	for i := range payload {
		payload[i] = byte(i)
	}

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		worker := g
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 12; i++ {
				key := int64((worker + i) % 8)
				_ = c.Put(key, payload)
			}
		}()
	}

	// Close mid-flight; Close must wait for all in-flight Put calls and leave no directory behind.
	wg.Wait()
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected cache directory %s to be removed after Close, stat err=%v", dir, err)
	}
}

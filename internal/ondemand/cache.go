package ondemand

import (
	"container/list"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const (
	// DefaultCacheCapBytes caps each active on-demand stream's rolling chunk cache at 2 GiB.
	DefaultCacheCapBytes int64 = 2 << 30
	// MinCacheCapBytes is the smallest permitted rolling cache cap (16 MiB for tests / tiny devices; UI enforces 256 MiB).
	MinCacheCapBytes int64 = 16 << 20
)

var (
	// ErrCacheClosed is returned when reading or writing a closed rolling cache.
	ErrCacheClosed = errors.New("on-demand stream cache is closed")
	// ErrChunkNotFound reports that a chunk is not currently cached (either never fetched or evicted).
	ErrChunkNotFound = errors.New("chunk not in rolling cache")
)

type cacheEntry struct {
	key  int64
	size int64
	elem *list.Element
}

// ChunkCache is a portable, disk-backed rolling cache of fixed or variable-sized media chunks.
// Each chunk is stored as an individual file so eviction is a plain os.Remove across Linux,
// macOS, Windows, and Unraid shfs/FUSE without filesystem-specific hole-punching.
type ChunkCache struct {
	mu          sync.Mutex
	putWG       sync.WaitGroup
	dir         string
	capBytes    int64
	usedBytes   int64
	closed      bool
	pinned      map[int64]bool
	inFlightPut map[int64]int
	entries     map[int64]*cacheEntry
	lru         *list.List // front = most recently used, back = eviction candidate
	isProtected func(key int64) bool
	onEvict     func(key int64)
}

// ChunkCacheOptions configures a rolling ChunkCache.
type ChunkCacheOptions struct {
	Dir         string
	CapBytes    int64
	IsProtected func(key int64) bool
	OnEvict     func(key int64)
}

// NewChunkCache creates a new rolling chunk cache inside opts.Dir.
func NewChunkCache(opts ChunkCacheOptions) (*ChunkCache, error) {
	if opts.Dir == "" {
		return nil, errors.New("cache directory is required")
	}
	abs, err := filepath.Abs(opts.Dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("create stream cache dir: %w", err)
	}
	capB := opts.CapBytes
	if capB <= 0 {
		capB = DefaultCacheCapBytes
	}
	if capB < MinCacheCapBytes {
		capB = MinCacheCapBytes
	}
	return &ChunkCache{
		dir:         abs,
		capBytes:    capB,
		pinned:      make(map[int64]bool),
		entries:     make(map[int64]*cacheEntry),
		lru:         list.New(),
		isProtected: opts.IsProtected,
		onEvict:     opts.OnEvict,
	}, nil
}

func (c *ChunkCache) chunkPath(key int64) string {
	return filepath.Join(c.dir, fmt.Sprintf("c_%d.bin", key))
}

// Pin permanently protects key from LRU eviction (used for head/tail container headers such as moov/Cues).
func (c *ChunkCache) Pin(key int64) {
	c.mu.Lock()
	c.pinned[key] = true
	c.mu.Unlock()
}

// Has reports whether key is currently cached on disk.
func (c *ChunkCache) Has(key int64) bool {
	c.mu.Lock()
	_, ok := c.entries[key]
	c.mu.Unlock()
	return ok
}

// UsedBytes returns the current total cached bytes.
func (c *ChunkCache) UsedBytes() int64 {
	c.mu.Lock()
	n := c.usedBytes
	c.mu.Unlock()
	return n
}

// CapBytes returns the configured hard cap in bytes.
func (c *ChunkCache) CapBytes() int64 {
	c.mu.Lock()
	n := c.capBytes
	c.mu.Unlock()
	return n
}

// Put writes a verified chunk atomically into the rolling cache and evicts older unpinned,
// unprotected chunks if total cached size exceeds CapBytes.
func (c *ChunkCache) Put(key int64, data []byte) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrCacheClosed
	}
	if c.inFlightPut == nil {
		c.inFlightPut = make(map[int64]int)
	}
	c.inFlightPut[key]++
	c.putWG.Add(1)
	dir := c.dir
	target := c.chunkPath(key)
	c.mu.Unlock()

	committed := false
	defer func() {
		if !committed {
			c.mu.Lock()
			if c.inFlightPut[key] <= 1 {
				delete(c.inFlightPut, key)
			} else {
				c.inFlightPut[key]--
			}
			c.mu.Unlock()
		}
		c.putWG.Done()
	}()

	tf, err := os.CreateTemp(dir, fmt.Sprintf("c_%d_*.tmp", key))
	if err != nil {
		return err
	}
	tmp := tf.Name()
	if _, err := tf.Write(data); err != nil {
		_ = tf.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := tf.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}

	var evicted []int64
	c.mu.Lock()
	if c.inFlightPut[key] <= 1 {
		delete(c.inFlightPut, key)
	} else {
		c.inFlightPut[key]--
	}
	committed = true
	if c.closed {
		c.mu.Unlock()
		_ = os.Remove(target)
		return ErrCacheClosed
	}
	size := int64(len(data))
	if existing, ok := c.entries[key]; ok {
		c.usedBytes -= existing.size
		existing.size = size
		c.usedBytes += size
		c.lru.MoveToFront(existing.elem)
	} else {
		ent := &cacheEntry{key: key, size: size}
		ent.elem = c.lru.PushFront(ent)
		c.entries[key] = ent
		c.usedBytes += size
	}
	evicted = c.evictLocked(key)
	for _, k := range evicted {
		_ = os.Remove(c.chunkPath(k))
	}
	cb := c.onEvict
	c.mu.Unlock()

	if cb != nil {
		for _, k := range evicted {
			cb(k)
		}
	}
	return nil
}

// ReadAt reads len(p) bytes starting at off within chunk key, updating LRU recency.
func (c *ChunkCache) ReadAt(key int64, p []byte, off int64) (int, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return 0, ErrCacheClosed
	}
	ent, ok := c.entries[key]
	if !ok {
		c.mu.Unlock()
		return 0, ErrChunkNotFound
	}
	c.lru.MoveToFront(ent.elem)
	path := c.chunkPath(key)
	c.mu.Unlock()

	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			c.dropMissing(key)
			return 0, ErrChunkNotFound
		}
		return 0, err
	}
	defer f.Close()
	return f.ReadAt(p, off)
}

func (c *ChunkCache) dropMissing(key int64) {
	c.mu.Lock()
	if ent, ok := c.entries[key]; ok {
		c.lru.Remove(ent.elem)
		delete(c.entries, key)
		c.usedBytes -= ent.size
		if c.usedBytes < 0 {
			c.usedBytes = 0
		}
	}
	c.mu.Unlock()
}

// Get returns the full contents of chunk key if cached.
func (c *ChunkCache) Get(key int64) ([]byte, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrCacheClosed
	}
	ent, ok := c.entries[key]
	if !ok {
		c.mu.Unlock()
		return nil, ErrChunkNotFound
	}
	c.lru.MoveToFront(ent.elem)
	path := c.chunkPath(key)
	c.mu.Unlock()

	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			c.dropMissing(key)
			return nil, ErrChunkNotFound
		}
		return nil, err
	}
	return b, nil
}

// Keys returns a snapshot of all currently cached chunk keys.
func (c *ChunkCache) Keys() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]int64, 0, len(c.entries))
	for k := range c.entries {
		out = append(out, k)
	}
	return out
}

// evictLocked drops least-recently-used chunks that are neither pinned, protected, nor the
// just-inserted keepKey until usedBytes <= capBytes. Caller holds c.mu.
func (c *ChunkCache) evictLocked(keepKey int64) []int64 {
	if c.usedBytes <= c.capBytes {
		return nil
	}
	var evicted []int64
	for elem := c.lru.Back(); elem != nil && c.usedBytes > c.capBytes; {
		prev := elem.Prev()
		ent := elem.Value.(*cacheEntry)
		if ent.key == keepKey || c.pinned[ent.key] || c.inFlightPut[ent.key] > 0 {
			elem = prev
			continue
		}
		if c.isProtected != nil && c.isProtected(ent.key) {
			elem = prev
			continue
		}
		c.lru.Remove(elem)
		delete(c.entries, ent.key)
		c.usedBytes -= ent.size
		evicted = append(evicted, ent.key)
		elem = prev
	}
	return evicted
}

// Close closes the cache and removes its temporary folder.
func (c *ChunkCache) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	dir := c.dir
	c.entries = nil
	c.lru = nil
	c.mu.Unlock()
	c.putWG.Wait()
	return os.RemoveAll(dir)
}

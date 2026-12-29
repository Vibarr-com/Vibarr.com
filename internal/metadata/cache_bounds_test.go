package metadata

import (
	"strconv"
	"testing"
	"time"
)

func TestPruneTTLMapDropsExpiredFirstThenSoonestToExpire(t *testing.T) {
	now := time.Now()
	m := map[string]time.Time{
		"expired-a": now.Add(-time.Minute),
		"expired-b": now.Add(-time.Second),
		"soon":      now.Add(time.Minute),
		"later":     now.Add(time.Hour),
	}
	id := func(v time.Time) time.Time { return v }

	if n := pruneTTLMap(m, 10, id, now); n != 0 || len(m) != 4 {
		t.Fatalf("under the cap nothing may be evicted: removed=%d len=%d", n, len(m))
	}
	if n := pruneTTLMap(m, 3, id, now); n != 2 {
		t.Fatalf("expected both expired entries removed, removed=%d", n)
	}
	if _, ok := m["soon"]; !ok {
		t.Fatalf("live entries must survive while expired ones free enough room: %v", m)
	}
	if n := pruneTTLMap(m, 2, id, now); n != 1 {
		t.Fatalf("expected one live eviction, removed=%d", n)
	}
	if _, ok := m["later"]; !ok || len(m) != 1 {
		t.Fatalf("the entry closest to expiry must go first, got %v", m)
	}
}

func TestSearchCacheStaysBoundedUnderSustainedInserts(t *testing.T) {
	c := NewClient(nil, nil)
	exp := time.Now().Add(time.Hour)
	c.mu.Lock()
	for i := 0; i < maxSearchCacheEntries*3; i++ {
		c.pruneSearchCacheLocked()
		c.cache["q:"+strconv.Itoa(i)] = cacheEntry{expiresAt: exp.Add(time.Duration(i) * time.Millisecond)}
	}
	for i := 0; i < maxTVDetailCacheEntries*2; i++ {
		c.pruneTVDetailCacheLocked()
		c.tvDetailCache[int64(i+1)] = tvDetailCacheEntry{expiresAt: exp}
	}
	for i := 0; i < maxTVSeasonCacheEntries*2; i++ {
		c.pruneTVSeasonCacheLocked()
		c.tvSeasonCache["s:"+strconv.Itoa(i)] = tvSeasonCacheEntry{expiresAt: exp}
	}
	_, newest := c.cache["q:"+strconv.Itoa(maxSearchCacheEntries*3-1)]
	c.mu.Unlock()

	search, detail, season := c.CacheSizes()
	if search > maxSearchCacheEntries || detail > maxTVDetailCacheEntries || season > maxTVSeasonCacheEntries {
		t.Fatalf("caches exceeded caps: search=%d detail=%d season=%d", search, detail, season)
	}
	if !newest {
		t.Fatalf("the newest entry must be kept")
	}
}

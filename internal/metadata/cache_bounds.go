package metadata

import "time"

// Hard caps for the in-memory TMDB caches. Entries already expire by TTL, but expired keys were only
// replaced on a repeat lookup, so a 24/7 server browsing thousands of titles grew these maps forever.
// Each insert now prunes expired entries once the cap is reached and, if still full, evicts the entries
// closest to expiry so memory stays bounded no matter how long Vibarr runs.
const (
	maxSearchCacheEntries   = 2048
	maxTVDetailCacheEntries = 1024
	maxTVSeasonCacheEntries = 4096
)

// pruneTTLMap makes room for one new entry in m (caller holds the lock). It returns how many entries it removed.
func pruneTTLMap[K comparable, V any](m map[K]V, limit int, expires func(V) time.Time, now time.Time) int {
	if limit <= 0 || len(m) < limit {
		return 0
	}
	removed := 0
	for k, v := range m {
		if !now.Before(expires(v)) {
			delete(m, k)
			removed++
		}
	}
	for len(m) >= limit {
		var victim K
		var soonest time.Time
		first := true
		for k, v := range m {
			if exp := expires(v); first || exp.Before(soonest) {
				victim, soonest, first = k, exp, false
			}
		}
		delete(m, victim)
		removed++
	}
	return removed
}

func (c *Client) pruneSearchCacheLocked() {
	pruneTTLMap(c.cache, maxSearchCacheEntries, func(e cacheEntry) time.Time { return e.expiresAt }, time.Now())
}

func (c *Client) pruneTVDetailCacheLocked() {
	pruneTTLMap(c.tvDetailCache, maxTVDetailCacheEntries, func(e tvDetailCacheEntry) time.Time { return e.expiresAt }, time.Now())
}

func (c *Client) pruneTVSeasonCacheLocked() {
	pruneTTLMap(c.tvSeasonCache, maxTVSeasonCacheEntries, func(e tvSeasonCacheEntry) time.Time { return e.expiresAt }, time.Now())
}

// CacheSizes reports the current entry counts of the TMDB caches (for diagnostics and tests).
func (c *Client) CacheSizes() (search, tvDetail, tvSeason int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.cache), len(c.tvDetailCache), len(c.tvSeasonCache)
}

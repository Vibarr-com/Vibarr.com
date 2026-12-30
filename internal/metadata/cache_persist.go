package metadata

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"time"
)

const persistTMDBCacheCap = 5000

type persistedSearchPayload struct {
	Hits    []MovieSearchHit `json:"hits"`
	HasMore bool             `json:"has_more"`
}

func (c *Client) getSearchCache(ctx context.Context, key string) ([]MovieSearchHit, bool, bool) {
	now := time.Now()
	c.mu.Lock()
	if ce, ok := c.cache[key]; ok && now.Before(ce.expiresAt) {
		hits := append([]MovieSearchHit(nil), ce.hits...)
		hasMore := ce.hasMore
		c.mu.Unlock()
		return hits, hasMore, true
	}
	gen := c.cacheGen
	c.mu.Unlock()

	if c.db == nil || c.db.Cache == nil {
		return nil, false, false
	}
	var raw string
	var expUnix int64
	err := c.db.Cache.QueryRowContext(ctx,
		"SELECT payload_json, expires_at FROM tmdb_cache WHERE cache_key = ? AND kind = 'search' AND expires_at > ?",
		key, now.UTC().Unix(),
	).Scan(&raw, &expUnix)
	if err != nil {
		return nil, false, false
	}
	var p persistedSearchPayload
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return nil, false, false
	}
	if p.Hits == nil {
		p.Hits = []MovieSearchHit{}
	}
	c.mu.Lock()
	if c.cacheGen == gen {
		c.pruneSearchCacheLocked()
		c.cache[key] = cacheEntry{hits: p.Hits, hasMore: p.HasMore, expiresAt: time.Unix(expUnix, 0).UTC()}
	}
	c.mu.Unlock()
	return append([]MovieSearchHit(nil), p.Hits...), p.HasMore, true
}

func (c *Client) putSearchCache(ctx context.Context, key string, hits []MovieSearchHit, hasMore bool, ttl time.Duration) {
	now := time.Now().UTC()
	exp := now.Add(ttl)
	stored := append([]MovieSearchHit(nil), hits...)
	c.mu.Lock()
	c.pruneSearchCacheLocked()
	c.cache[key] = cacheEntry{hits: stored, hasMore: hasMore, expiresAt: exp}
	c.mu.Unlock()

	c.persistCacheJSON(ctx, key, "search", persistedSearchPayload{Hits: stored, HasMore: hasMore}, now, exp)
}

func (c *Client) getTVDetailCache(ctx context.Context, tmdbID int64) (*TVDetails, error, bool) {
	now := time.Now()
	c.mu.Lock()
	if ce, ok := c.tvDetailCache[tmdbID]; ok && now.Before(ce.expiresAt) {
		val, err := ce.val, ce.err
		c.mu.Unlock()
		if err != nil {
			return nil, err, true
		}
		cp := *val
		cp.Seasons = append([]TVSeasonStub(nil), val.Seasons...)
		return &cp, nil, true
	}
	gen := c.cacheGen
	c.mu.Unlock()

	if c.db == nil || c.db.Cache == nil {
		return nil, nil, false
	}
	cacheKey := "tvdetail:" + strconv.FormatInt(tmdbID, 10)
	var raw string
	var expUnix int64
	err := c.db.Cache.QueryRowContext(ctx,
		"SELECT payload_json, expires_at FROM tmdb_cache WHERE cache_key = ? AND kind = 'tv_detail' AND expires_at > ?",
		cacheKey, now.UTC().Unix(),
	).Scan(&raw, &expUnix)
	if err != nil {
		return nil, nil, false
	}
	var out TVDetails
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, nil, false
	}
	c.mu.Lock()
	if c.cacheGen == gen {
		c.pruneTVDetailCacheLocked()
		c.tvDetailCache[tmdbID] = tvDetailCacheEntry{val: &out, expiresAt: time.Unix(expUnix, 0).UTC()}
	}
	c.mu.Unlock()
	cp := out
	cp.Seasons = append([]TVSeasonStub(nil), out.Seasons...)
	return &cp, nil, true
}

func (c *Client) putTVDetailCache(ctx context.Context, tmdbID int64, val *TVDetails, ttl time.Duration) {
	now := time.Now().UTC()
	exp := now.Add(ttl)
	c.mu.Lock()
	c.pruneTVDetailCacheLocked()
	c.tvDetailCache[tmdbID] = tvDetailCacheEntry{val: val, expiresAt: exp}
	c.mu.Unlock()

	c.persistCacheJSON(ctx, "tvdetail:"+strconv.FormatInt(tmdbID, 10), "tv_detail", val, now, exp)
}

func (c *Client) getTVSeasonCache(ctx context.Context, key string) (*TVSeason, error, bool) {
	now := time.Now()
	c.mu.Lock()
	if ce, ok := c.tvSeasonCache[key]; ok && now.Before(ce.expiresAt) {
		val, err := ce.val, ce.err
		c.mu.Unlock()
		if err != nil {
			return nil, err, true
		}
		cp := *val
		cp.Episodes = append([]TVEpisode(nil), val.Episodes...)
		return &cp, nil, true
	}
	gen := c.cacheGen
	c.mu.Unlock()

	if c.db == nil || c.db.Cache == nil {
		return nil, nil, false
	}
	cacheKey := "tvseason:" + key
	var raw string
	var expUnix int64
	err := c.db.Cache.QueryRowContext(ctx,
		"SELECT payload_json, expires_at FROM tmdb_cache WHERE cache_key = ? AND kind = 'tv_season' AND expires_at > ?",
		cacheKey, now.UTC().Unix(),
	).Scan(&raw, &expUnix)
	if err != nil {
		return nil, nil, false
	}
	var out TVSeason
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, nil, false
	}
	c.mu.Lock()
	if c.cacheGen == gen {
		c.pruneTVSeasonCacheLocked()
		c.tvSeasonCache[key] = tvSeasonCacheEntry{val: &out, expiresAt: time.Unix(expUnix, 0).UTC()}
	}
	c.mu.Unlock()
	cp := out
	cp.Episodes = append([]TVEpisode(nil), out.Episodes...)
	return &cp, nil, true
}

func (c *Client) putTVSeasonCache(ctx context.Context, key string, val *TVSeason, ttl time.Duration) {
	now := time.Now().UTC()
	exp := now.Add(ttl)
	c.mu.Lock()
	c.pruneTVSeasonCacheLocked()
	c.tvSeasonCache[key] = tvSeasonCacheEntry{val: val, expiresAt: exp}
	c.mu.Unlock()

	c.persistCacheJSON(ctx, "tvseason:"+key, "tv_season", val, now, exp)
}

func (c *Client) persistCacheJSON(ctx context.Context, cacheKey, kind string, payload any, now, exp time.Time) {
	if c.db == nil || c.db.Cache == nil {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil || len(raw) > 512*1024 {
		return
	}
	nowUnix := now.Unix()
	expUnix := exp.Unix()
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = c.db.WriteCache(writeCtx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(writeCtx,
			"INSERT INTO tmdb_cache (cache_key, kind, payload_json, expires_at, updated_at) VALUES (?, ?, ?, ?, ?) "+
				"ON CONFLICT(cache_key) DO UPDATE SET kind = excluded.kind, payload_json = excluded.payload_json, expires_at = excluded.expires_at, updated_at = excluded.updated_at",
			cacheKey, kind, string(raw), expUnix, nowUnix,
		); err != nil {
			return err
		}
		var total int
		if err := tx.QueryRowContext(writeCtx, "SELECT COUNT(*) FROM tmdb_cache").Scan(&total); err == nil && total > persistTMDBCacheCap {
			_, _ = tx.ExecContext(writeCtx, "DELETE FROM tmdb_cache WHERE expires_at <= ?", nowUnix)
			if err := tx.QueryRowContext(writeCtx, "SELECT COUNT(*) FROM tmdb_cache").Scan(&total); err == nil && total > persistTMDBCacheCap {
				excess := total - persistTMDBCacheCap
				_, _ = tx.ExecContext(writeCtx,
					"DELETE FROM tmdb_cache WHERE cache_key IN (SELECT cache_key FROM tmdb_cache ORDER BY expires_at ASC, updated_at ASC LIMIT ?)",
					excess,
				)
			}
		}
		return nil
	})
}

func (c *Client) clearPersistentCache(ctx context.Context) {
	if c.db == nil || c.db.Cache == nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = c.db.WriteCache(writeCtx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(writeCtx, "DELETE FROM tmdb_cache")
		return err
	})
}

CREATE TABLE IF NOT EXISTS iptv_epg_programs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	source_id INTEGER NOT NULL,
	generation INTEGER NOT NULL DEFAULT 1,
	channel_tvg_id TEXT NOT NULL DEFAULT '',
	channel_name TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL DEFAULT '',
	subtitle TEXT NOT NULL DEFAULT '',
	description TEXT NOT NULL DEFAULT '',
	category TEXT NOT NULL DEFAULT '',
	start_utc TEXT NOT NULL,
	end_utc TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_iptv_epg_programs_window ON iptv_epg_programs(channel_tvg_id, start_utc, end_utc);
CREATE INDEX IF NOT EXISTS idx_iptv_epg_programs_source ON iptv_epg_programs(source_id, generation);
CREATE INDEX IF NOT EXISTS idx_iptv_epg_programs_end ON iptv_epg_programs(end_utc);

CREATE TABLE IF NOT EXISTS tmdb_cache (
	cache_key TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	expires_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tmdb_cache_expires ON tmdb_cache(expires_at);
CREATE INDEX IF NOT EXISTS idx_tmdb_cache_kind_updated ON tmdb_cache(kind, updated_at);

-- Instant Watch on Demand: per-user streaming permission, VPN warning dismissal, and library-bound virtual stream sources.
ALTER TABLE users ADD COLUMN can_stream_ondemand INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN ondemand_vpn_warn_dismissed INTEGER NOT NULL DEFAULT 0;

UPDATE users SET can_stream_ondemand = 1 WHERE role = 'owner';

CREATE TABLE IF NOT EXISTS stream_sources (
	id                   INTEGER PRIMARY KEY AUTOINCREMENT,
	media_type           TEXT NOT NULL CHECK (media_type IN ('movie', 'tv')),
	title_id             INTEGER NOT NULL DEFAULT 0,
	episode_id           INTEGER NOT NULL DEFAULT 0,
	protocol             TEXT NOT NULL CHECK (protocol IN ('torrent', 'usenet')),
	release_title        TEXT NOT NULL DEFAULT '',
	source_uri           TEXT NOT NULL DEFAULT '',
	info_hash            TEXT NOT NULL DEFAULT '',
	file_index           INTEGER NOT NULL DEFAULT -1,
	file_name            TEXT NOT NULL DEFAULT '',
	file_size            INTEGER NOT NULL DEFAULT 0,
	indexer_name         TEXT NOT NULL DEFAULT '',
	quality_label        TEXT NOT NULL DEFAULT '',
	health_status        TEXT NOT NULL DEFAULT 'unknown' CHECK (health_status IN ('unknown', 'healthy', 'degraded', 'dead')),
	health_summary       TEXT NOT NULL DEFAULT '',
	streamable_container INTEGER NOT NULL DEFAULT 1,
	promoted_download_id INTEGER NOT NULL DEFAULT 0,
	created_at           TEXT NOT NULL,
	updated_at           TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_stream_sources_library ON stream_sources(media_type, title_id, episode_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_stream_sources_hash ON stream_sources(info_hash) WHERE info_hash != '';

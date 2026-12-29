-- IPTV Multi-Source Logical Channels (primary + backup failover sources) & Cleaned M3U/XMLTV Export Tokens
CREATE TABLE IF NOT EXISTS iptv_logical_channels (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    name           TEXT NOT NULL,
    channel_number INTEGER NOT NULL DEFAULT 0,
    group_title    TEXT NOT NULL DEFAULT '',
    tvg_id         TEXT NOT NULL DEFAULT '',
    logo_url       TEXT NOT NULL DEFAULT '',
    enabled        INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    kid_safe       INTEGER NOT NULL DEFAULT 0 CHECK (kid_safe IN (0, 1)),
    created_at     TEXT NOT NULL,
    updated_at     TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS iptv_logical_sources (
    logical_channel_id INTEGER NOT NULL REFERENCES iptv_logical_channels(id) ON DELETE CASCADE,
    channel_id         INTEGER NOT NULL REFERENCES iptv_channels(id) ON DELETE CASCADE,
    priority           INTEGER NOT NULL DEFAULT 1,
    cooldown_until     TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (logical_channel_id, channel_id)
);

CREATE INDEX IF NOT EXISTS idx_iptv_logical_sources_prio ON iptv_logical_sources(logical_channel_id, priority ASC);

CREATE TABLE IF NOT EXISTS iptv_export_tokens (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    name         TEXT NOT NULL DEFAULT 'External Player',
    token_prefix TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    revoked_at   TEXT NOT NULL DEFAULT '',
    last_used_at TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_iptv_export_tokens_active ON iptv_export_tokens(revoked_at, token_hash);

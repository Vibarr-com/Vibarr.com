-- Account expiration grace/lapse windows, household PIN/curfew, and user playback preferences
ALTER TABLE users ADD COLUMN grace_days INTEGER NOT NULL DEFAULT -1;
ALTER TABLE users ADD COLUMN renewal_requested_at TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN renewal_note TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN pin_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN curfew_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE users ADD COLUMN prefs_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE sessions ADD COLUMN auth_via TEXT NOT NULL DEFAULT 'password';

-- Enriched media defect reports and automatic system health flagging
ALTER TABLE media_issues ADD COLUMN source TEXT NOT NULL DEFAULT 'user';
ALTER TABLE media_issues ADD COLUMN stream_mode TEXT NOT NULL DEFAULT '';
ALTER TABLE media_issues ADD COLUMN position_sec REAL NOT NULL DEFAULT 0;
ALTER TABLE media_issues ADD COLUMN diagnostics_json TEXT NOT NULL DEFAULT '{}';

CREATE INDEX IF NOT EXISTS idx_media_issues_rel_cat_status ON media_issues(rel_path, category, status);

-- Just-in-time pilot monitoring, franchise collections, and digital release dates
ALTER TABLE titles ADD COLUMN monitor_mode TEXT NOT NULL DEFAULT 'all';
ALTER TABLE titles ADD COLUMN collection_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE titles ADD COLUMN collection_name TEXT NOT NULL DEFAULT '';
ALTER TABLE titles ADD COLUMN digital_release_date TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_titles_collection_id ON titles(collection_id) WHERE collection_id > 0;

-- Per-user, per-series remembered audio/subtitle/speed preferences
CREATE TABLE IF NOT EXISTS user_show_prefs (
    user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title_id       INTEGER NOT NULL REFERENCES titles(id) ON DELETE CASCADE,
    audio_lang     TEXT NOT NULL DEFAULT '',
    audio_track    INTEGER NOT NULL DEFAULT -1,
    subtitle_key   TEXT NOT NULL DEFAULT '',
    subtitle_lang  TEXT NOT NULL DEFAULT '',
    playback_speed REAL NOT NULL DEFAULT 1.0,
    audio_boost    TEXT NOT NULL DEFAULT 'off',
    updated_at     TEXT NOT NULL,
    PRIMARY KEY (user_id, title_id)
);

-- Personal Watchlist with optional auto-request & playable notifications
CREATE TABLE IF NOT EXISTS user_watchlist (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    media_type   TEXT NOT NULL DEFAULT 'movie',
    tmdb_id      INTEGER NOT NULL,
    title        TEXT NOT NULL,
    year         INTEGER NOT NULL DEFAULT 0,
    poster_path  TEXT NOT NULL DEFAULT '',
    auto_request INTEGER NOT NULL DEFAULT 0,
    notified_at  TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    UNIQUE(user_id, media_type, tmdb_id)
);

CREATE INDEX IF NOT EXISTS idx_user_watchlist_user ON user_watchlist(user_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_user_watchlist_tmdb ON user_watchlist(media_type, tmdb_id);

-- Household "+1 / Notify Me Too" votes on shared requests
CREATE TABLE IF NOT EXISTS request_votes (
    request_id INTEGER NOT NULL REFERENCES requests(id) ON DELETE CASCADE,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    username   TEXT NOT NULL DEFAULT '',
    ready_seen INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    PRIMARY KEY (request_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_request_votes_user ON request_votes(user_id, ready_seen);

-- External public watchlist / RSS / list auto-sync feeds
CREATE TABLE IF NOT EXISTS import_lists (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    name              TEXT NOT NULL,
    kind              TEXT NOT NULL DEFAULT 'rss',
    url               TEXT NOT NULL,
    media_type        TEXT NOT NULL DEFAULT 'movie',
    enabled           INTEGER NOT NULL DEFAULT 1,
    auto_grab         INTEGER NOT NULL DEFAULT 0,
    max_per_sync      INTEGER NOT NULL DEFAULT 20,
    sync_interval_min INTEGER NOT NULL DEFAULT 360,
    last_synced_at    TEXT NOT NULL DEFAULT '',
    last_added_count  INTEGER NOT NULL DEFAULT 0,
    last_error        TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL
);

-- Ignored duplicate pairs in the Duplicate & Wasted-Space Auditor
CREATE TABLE IF NOT EXISTS duplicate_ignores (
    pair_key   TEXT PRIMARY KEY,
    note       TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

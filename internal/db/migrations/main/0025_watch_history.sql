-- Playback session history for server and personal watch statistics.
-- Respects admin opt-out (watch_stats_enabled = false skips all writes) and zero-trigger backup policy.
CREATE TABLE IF NOT EXISTS watch_history (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	session_key TEXT NOT NULL UNIQUE,
	user_id INTEGER NOT NULL,
	username TEXT NOT NULL DEFAULT '',
	media_type TEXT NOT NULL DEFAULT '',
	title_id INTEGER NOT NULL DEFAULT 0,
	tmdb_id INTEGER NOT NULL DEFAULT 0,
	title TEXT NOT NULL DEFAULT '',
	year INTEGER NOT NULL DEFAULT 0,
	season INTEGER NOT NULL DEFAULT 0,
	episode INTEGER NOT NULL DEFAULT 0,
	episode_title TEXT NOT NULL DEFAULT '',
	poster_url TEXT NOT NULL DEFAULT '',
	rel_path TEXT NOT NULL DEFAULT '',
	play_mode TEXT NOT NULL DEFAULT 'direct_play',
	client_name TEXT NOT NULL DEFAULT '',
	started_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	watched_sec INTEGER NOT NULL DEFAULT 0 CHECK (watched_sec >= 0),
	duration_s REAL NOT NULL DEFAULT 0 CHECK (duration_s >= 0),
	completed INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_watch_history_updated ON watch_history(updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_watch_history_user_updated ON watch_history(user_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_watch_history_started ON watch_history(started_at DESC);
CREATE INDEX IF NOT EXISTS idx_watch_history_media_title ON watch_history(media_type, title_id, updated_at DESC);

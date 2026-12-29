-- Watch progress is keyed by library folder as well as path, so the same relative path in two
-- folders keeps separate progress. root_id '' is the main folder; media_uid names the library
-- item ('slot:12', 'episode:7', 'channel:3') when one is known.
CREATE TABLE watch_progress_next (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	root_id TEXT NOT NULL DEFAULT '',
	rel_path TEXT NOT NULL,
	media_uid TEXT NOT NULL DEFAULT '',
	title_id INTEGER REFERENCES titles(id) ON DELETE SET NULL,
	episode_id INTEGER REFERENCES episodes(id) ON DELETE SET NULL,
	media_type TEXT NOT NULL DEFAULT '',
	tmdb_id INTEGER NOT NULL DEFAULT 0,
	position_s REAL NOT NULL DEFAULT 0 CHECK (position_s >= 0),
	duration_s REAL NOT NULL DEFAULT 0 CHECK (duration_s >= 0),
	completed INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL,
	UNIQUE(user_id, root_id, rel_path)
);

INSERT INTO watch_progress_next (id, user_id, root_id, rel_path, media_uid, title_id, episode_id, media_type, tmdb_id, position_s, duration_s, completed, updated_at)
SELECT wp.id, wp.user_id, '', wp.rel_path, '',
	CASE WHEN wp.title_id IN (SELECT id FROM titles) THEN wp.title_id END,
	CASE WHEN wp.episode_id IN (SELECT id FROM episodes) THEN wp.episode_id END,
	wp.media_type, wp.tmdb_id,
	MAX(wp.position_s, 0), MAX(wp.duration_s, 0), wp.completed, wp.updated_at
FROM watch_progress wp
WHERE wp.user_id IN (SELECT id FROM users);

DROP TABLE watch_progress;
ALTER TABLE watch_progress_next RENAME TO watch_progress;

CREATE INDEX IF NOT EXISTS idx_watch_progress_user_updated ON watch_progress(user_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_watch_progress_rel ON watch_progress(rel_path, updated_at);
CREATE INDEX IF NOT EXISTS idx_watch_progress_user_uid ON watch_progress(user_id, media_uid) WHERE media_uid != '';

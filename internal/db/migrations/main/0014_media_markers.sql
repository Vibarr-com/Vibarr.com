-- Skip-intro and skip-credits timestamps for library files, one row per file.
CREATE TABLE IF NOT EXISTS media_skip_markers (
	root_id TEXT NOT NULL,
	rel_path TEXT NOT NULL,
	intro_start_s REAL,
	intro_end_s REAL,
	credits_start_s REAL,
	credits_end_s REAL,
	source TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL,
	PRIMARY KEY (root_id, rel_path)
);
CREATE INDEX IF NOT EXISTS idx_media_skip_markers_updated ON media_skip_markers(updated_at);

CREATE TABLE IF NOT EXISTS events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	type TEXT NOT NULL,
	level TEXT NOT NULL DEFAULT 'info',
	v INTEGER NOT NULL DEFAULT 1,
	ts TEXT NOT NULL,
	entity_kind TEXT,
	entity_id TEXT,
	data_json TEXT NOT NULL DEFAULT '{}'
);

CREATE INDEX IF NOT EXISTS idx_events_type_ts ON events(type, ts);
CREATE INDEX IF NOT EXISTS idx_events_ts ON events(ts);
CREATE INDEX IF NOT EXISTS idx_events_entity ON events(entity_kind, entity_id);

CREATE INDEX IF NOT EXISTS idx_events_level_id ON events(level, id);
CREATE INDEX IF NOT EXISTS idx_events_type_level_ts ON events(type, level, ts);

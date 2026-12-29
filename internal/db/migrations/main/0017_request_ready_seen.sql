-- Remembers which "ready to watch" notices a requester has already dismissed.
CREATE TABLE IF NOT EXISTS request_ready_seen (
	request_id INTEGER PRIMARY KEY REFERENCES requests(id) ON DELETE CASCADE,
	seen_at    TEXT NOT NULL
);

-- Requests that were already complete before this table existed do not raise a notice.
INSERT OR IGNORE INTO request_ready_seen (request_id, seen_at)
SELECT id, updated_at FROM requests WHERE status = 'fulfilled';

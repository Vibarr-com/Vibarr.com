-- 1. Idempotent repair for installations upgraded before initial library root seeding:
--    backfill immutable final_root_id on historical imported downloads from unambiguous
--    slot, episode, or title assignments (or main root when only one library root exists).
UPDATE downloads
SET final_root_id = COALESCE(
    NULLIF((SELECT s.root_id FROM slots s WHERE s.id = downloads.slot_id), ''),
    NULLIF((SELECT e.root_id FROM episodes e WHERE e.id = downloads.episode_id), ''),
    NULLIF((SELECT tl.root_id FROM title_locations tl WHERE tl.title_id = downloads.title_id), ''),
    CASE WHEN (SELECT COUNT(*) FROM library_roots) = 1
         THEN (SELECT lr.id FROM library_roots lr WHERE lr.is_main = 1 LIMIT 1)
         ELSE '' END,
    ''
)
WHERE final_path <> '' AND final_root_id = '';

-- 2. Durable opaque playback identity & bounded catalog index.
--    Provides O(1) indexed cold lookup by opaque_id (PRIMARY KEY) and bounded SQL pagination
--    ordered by (sort_name, opaque_id) without repeated full-library walks or multi-table scans.
CREATE TABLE IF NOT EXISTS watch_media_index (
    opaque_id      TEXT PRIMARY KEY,
    root_id        TEXT NOT NULL DEFAULT '',
    rel_path       TEXT NOT NULL,
    name           TEXT NOT NULL DEFAULT '',
    sort_name      TEXT NOT NULL DEFAULT '',
    media_type     TEXT NOT NULL DEFAULT 'movie',
    title          TEXT NOT NULL DEFAULT '',
    year           INTEGER NOT NULL DEFAULT 0,
    poster_url     TEXT NOT NULL DEFAULT '',
    overview       TEXT NOT NULL DEFAULT '',
    season         INTEGER NOT NULL DEFAULT 0,
    episode        INTEGER NOT NULL DEFAULT 0,
    episode_name   TEXT NOT NULL DEFAULT '',
    size_bytes     INTEGER NOT NULL DEFAULT 0,
    ext            TEXT NOT NULL DEFAULT '',
    subtitles_json TEXT NOT NULL DEFAULT '[]',
    title_id       INTEGER NOT NULL DEFAULT 0,
    episode_id     INTEGER NOT NULL DEFAULT 0,
    updated_at     TEXT NOT NULL DEFAULT ''
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_watch_media_index_root_rel
    ON watch_media_index(root_id, rel_path);

CREATE INDEX IF NOT EXISTS idx_watch_media_index_sort
    ON watch_media_index(sort_name, opaque_id);

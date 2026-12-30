-- 1. Explicit provenance for downloads.final_root_id so historical migrations can distinguish
--    authoritative importer assignments ('import'), unambiguous single-root installs ('single_root'),
--    and mount-verified disk repairs ('disk_unique') from speculative pre-0012 inferences.
ALTER TABLE downloads ADD COLUMN final_root_source TEXT NOT NULL DEFAULT '';

UPDATE downloads
SET final_root_source = 'single_root'
WHERE final_path <> '' AND final_root_id <> '' AND final_root_source = ''
  AND (SELECT COUNT(*) FROM library_roots) <= 1;

-- Forward repair for multi-root installations previously upgraded through old migrations 0008/0009:
-- clear unverified guesses on rows created on or before an earlier release's 0008/0009 ran, while
-- preserving authoritative importer assignments recorded after those migrations ran.
UPDATE downloads
SET final_root_id = '',
    final_root_source = 'legacy_unverified'
WHERE final_path <> '' AND final_root_id <> '' AND final_root_source = ''
  AND (SELECT COUNT(*) FROM library_roots) > 1
  AND EXISTS (
      SELECT 1 FROM schema_migrations m
      WHERE m.version IN (8, 9)
        AND julianday(downloads.created_at) <= julianday(m.applied_at)
        AND (m.version = 8 OR m.applied_at < COALESCE((SELECT applied_at FROM schema_migrations WHERE version = 11), '9999-12-31T23:59:59Z'))
  );

UPDATE downloads
SET final_root_source = 'import'
WHERE final_path <> '' AND final_root_id <> '' AND final_root_source = ''
  AND (SELECT COUNT(*) FROM library_roots) > 1;

-- 2. Record observed filesystem device identity on mounted secondary roots so an unmounted
--    mountpoint containing residual files (.DS_Store, placeholders) is never mistaken for mounted.
ALTER TABLE library_roots ADD COLUMN mount_dev_id TEXT NOT NULL DEFAULT '';

-- 3. Expression index for case-insensitive per-user progress enrichment (O(log N) per page item).
CREATE INDEX IF NOT EXISTS idx_watch_progress_user_lower_rel
    ON watch_progress(user_id, LOWER(rel_path));

-- 4. Covering/point-lookup indexes for O(log N) restricted viewer authorization and reverse lookups.
CREATE INDEX IF NOT EXISTS idx_channel_items_file_title
    ON channel_items(file_path, title_id);

CREATE INDEX IF NOT EXISTS idx_kids_title_allowlist_title_user
    ON kids_title_allowlist(title_id, kid_user_id);

-- 5. Persisted per-viewer eligibility index ordered by (user_id, sort_name, opaque_id)
--    for O(log N + page) restricted catalog pagination across both sparse and dense allowlists.
--    Maintained transactionally in Go (zero SQLite triggers, preserving backup schema safety).
CREATE TABLE IF NOT EXISTS watch_viewer_index (
    user_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    opaque_id TEXT    NOT NULL REFERENCES watch_media_index(opaque_id) ON DELETE CASCADE,
    sort_name TEXT    NOT NULL,
    PRIMARY KEY (user_id, sort_name, opaque_id)
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS idx_watch_viewer_index_opaque
    ON watch_viewer_index(opaque_id);

-- 6. Persisted indexed peer catalog items for O(log N + page) multi-peer cursor traversal
--    without reloading or unmarshaling complete peer catalogs on every page.
CREATE TABLE IF NOT EXISTS watch_peer_index (
    peer_id        INTEGER NOT NULL REFERENCES exchange_peers(id) ON DELETE CASCADE,
    item_id        TEXT    NOT NULL,
    server_name    TEXT    NOT NULL DEFAULT '',
    name           TEXT    NOT NULL DEFAULT '',
    sort_name      TEXT    NOT NULL DEFAULT '',
    media_type     TEXT    NOT NULL DEFAULT 'movie',
    title          TEXT    NOT NULL DEFAULT '',
    year           INTEGER NOT NULL DEFAULT 0,
    poster_url     TEXT    NOT NULL DEFAULT '',
    overview       TEXT    NOT NULL DEFAULT '',
    season         INTEGER NOT NULL DEFAULT 0,
    episode        INTEGER NOT NULL DEFAULT 0,
    episode_name   TEXT    NOT NULL DEFAULT '',
    size_bytes     INTEGER NOT NULL DEFAULT 0,
    ext            TEXT    NOT NULL DEFAULT '',
    subtitles_json TEXT    NOT NULL DEFAULT '[]',
    updated_at     TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (peer_id, item_id)
);

CREATE INDEX IF NOT EXISTS idx_watch_peer_index_sort
    ON watch_peer_index(sort_name, peer_id, item_id);

-- 7. O(1) incrementally maintained catalog counters ('all', 'peers', 'user:<id>').
CREATE TABLE IF NOT EXISTS watch_index_counts (
    scope_key  TEXT PRIMARY KEY,
    item_count INTEGER NOT NULL DEFAULT 0
) WITHOUT ROWID;

-- Backfill watch_viewer_index and watch_index_counts for any already-indexed rows.
INSERT OR IGNORE INTO watch_viewer_index(user_id, opaque_id, sort_name)
SELECT ka.kid_user_id, w.opaque_id, w.sort_name
FROM kids_title_allowlist ka
INNER JOIN watch_media_index w ON w.catalog_title_id = ka.title_id;

INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count)
SELECT 'all', COUNT(*) FROM watch_media_index;

INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count)
SELECT 'peers', COUNT(*) FROM watch_peer_index;

INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count)
SELECT 'user:' || user_id, COUNT(*) FROM watch_viewer_index GROUP BY user_id;

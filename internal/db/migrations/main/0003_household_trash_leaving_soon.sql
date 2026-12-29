-- Granular multi-user controls (temporary guest expiry, daily/weekly quotas, per-user stream caps)
ALTER TABLE users ADD COLUMN expires_at TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN quota_period TEXT NOT NULL DEFAULT 'weekly';
ALTER TABLE users ADD COLUMN max_streams INTEGER NOT NULL DEFAULT 0;

-- Cleanup grace-period support for Leaving Soon shelf
ALTER TABLE cleanup_rules ADD COLUMN grace_days INTEGER NOT NULL DEFAULT 0;

-- Same-volume Library Recycle Bin (Undo safety net for cleanup & upgrade replacements)
CREATE TABLE IF NOT EXISTS library_trash (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    original_rel_path TEXT NOT NULL,
    trash_rel_path    TEXT NOT NULL UNIQUE,
    title_id          INTEGER NOT NULL DEFAULT 0,
    episode_id        INTEGER NOT NULL DEFAULT 0,
    media_type        TEXT NOT NULL DEFAULT '',
    title_name        TEXT NOT NULL DEFAULT '',
    size_bytes        INTEGER NOT NULL DEFAULT 0,
    reason            TEXT NOT NULL DEFAULT 'cleanup',
    rule_id           INTEGER NOT NULL DEFAULT 0,
    trashed_at        TEXT NOT NULL,
    expires_at        TEXT NOT NULL,
    restored_at       TEXT NOT NULL DEFAULT '',
    purged_at         TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_library_trash_active ON library_trash(restored_at, purged_at, expires_at);

-- Leaving Soon grace-period shelf (durable pending cleanup state with 1-click Keep)
CREATE TABLE IF NOT EXISTS cleanup_leaving_soon (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    rule_id          INTEGER NOT NULL,
    kind             TEXT NOT NULL,
    item_id          INTEGER NOT NULL DEFAULT 0,
    title_id         INTEGER NOT NULL DEFAULT 0,
    rel_path         TEXT NOT NULL,
    title_name       TEXT NOT NULL DEFAULT '',
    poster_url       TEXT NOT NULL DEFAULT '',
    size_bytes       INTEGER NOT NULL DEFAULT 0,
    first_flagged_at TEXT NOT NULL,
    delete_after_at  TEXT NOT NULL,
    status           TEXT NOT NULL DEFAULT 'pending',
    updated_at       TEXT NOT NULL,
    UNIQUE(rule_id, rel_path)
);

CREATE INDEX IF NOT EXISTS idx_cleanup_leaving_soon_status ON cleanup_leaving_soon(status, delete_after_at);

-- Daily storage growth & conversion/cleanup savings snapshots
CREATE TABLE IF NOT EXISTS storage_snapshots (
    day                   TEXT NOT NULL,
    volume_key            TEXT NOT NULL,
    free_bytes            INTEGER NOT NULL DEFAULT 0,
    total_bytes           INTEGER NOT NULL DEFAULT 0,
    library_bytes         INTEGER NOT NULL DEFAULT 0,
    reclaimed_bytes       INTEGER NOT NULL DEFAULT 0,
    converted_saved_bytes INTEGER NOT NULL DEFAULT 0,
    trash_bytes           INTEGER NOT NULL DEFAULT 0,
    created_at            TEXT NOT NULL,
    PRIMARY KEY (day, volume_key)
);

-- Rebuildable cache of remote peer server watch catalogs
CREATE TABLE IF NOT EXISTS exchange_catalog_cache (
    peer_id      INTEGER PRIMARY KEY,
    payload_json TEXT NOT NULL,
    item_count   INTEGER NOT NULL DEFAULT 0,
    fetched_at   TEXT NOT NULL,
    expires_at   TEXT NOT NULL
);

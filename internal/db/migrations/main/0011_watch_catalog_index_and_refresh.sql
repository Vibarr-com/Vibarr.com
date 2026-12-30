-- 1. Track exact cataloged title_id on watch_media_index (populated only on exact root_id + rel_path
--    matches against slots, episodes, or channel_items) so restricted-viewer catalog queries filter
--    directly via indexed SQL against kids_title_allowlist without reconstructing allowlists.
ALTER TABLE watch_media_index ADD COLUMN catalog_title_id INTEGER NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS idx_watch_media_index_catalog_sort
    ON watch_media_index(catalog_title_id, sort_name, opaque_id);

-- 2. Trigger one automatic index refresh on upgrade so existing watch_media_index rows populate
--    catalog_title_id immediately instead of returning empty restricted catalogs until idle refresh.
DELETE FROM schema_meta WHERE key = 'watch_index_fingerprint';

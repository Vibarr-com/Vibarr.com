-- Covering index for creator allowlist path lookups (eliminates full SCAN channel_items).
CREATE INDEX IF NOT EXISTS idx_channel_items_title_file
    ON channel_items(title_id, file_path) WHERE file_path != '';

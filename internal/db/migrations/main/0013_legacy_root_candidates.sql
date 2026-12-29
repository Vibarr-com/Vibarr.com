-- Retain historical unverified root candidates separately from verified final_root_id
-- while preserving immutable checksums for all previously applied migrations.
ALTER TABLE downloads ADD COLUMN legacy_final_root_id TEXT NOT NULL DEFAULT '';

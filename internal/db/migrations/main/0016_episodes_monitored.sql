-- Add per-episode monitored flag so granular season/episode requests hunt only requested episodes.
ALTER TABLE episodes ADD COLUMN monitored INTEGER NOT NULL DEFAULT 1;

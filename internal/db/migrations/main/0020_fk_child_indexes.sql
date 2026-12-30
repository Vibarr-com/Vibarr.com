-- Add missing foreign-key child indexes so title/channel deletes and user sign-out
-- avoid full-table scans on watch_progress, iptv_logical_sources, and sessions.
CREATE INDEX IF NOT EXISTS idx_watch_progress_title_id
    ON watch_progress(title_id) WHERE title_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_watch_progress_episode_id
    ON watch_progress(episode_id) WHERE episode_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_iptv_logical_sources_channel_id
    ON iptv_logical_sources(channel_id);

CREATE INDEX IF NOT EXISTS idx_sessions_user_id
    ON sessions(user_id);

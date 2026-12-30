-- Granular TV request targets (entire show, specific seasons, or single episodes)
-- Existing requests with zero child rows retain whole-title behavior.
CREATE TABLE IF NOT EXISTS request_targets (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    request_id     INTEGER NOT NULL REFERENCES requests(id) ON DELETE CASCADE,
    scope          TEXT NOT NULL DEFAULT 'title' CHECK (scope IN ('title', 'season', 'episode')),
    season_number  INTEGER NOT NULL DEFAULT 0,
    episode_number INTEGER NOT NULL DEFAULT 0,
    UNIQUE(request_id, scope, season_number, episode_number)
);

CREATE INDEX IF NOT EXISTS idx_request_targets_req ON request_targets(request_id);

-- Household Media Issues inbox (playback, audio, subtitles, wrong file, corrupt media, metadata)
-- Reporting an issue never triggers automatic deletion; owner triages and resolves cleanly.
CREATE TABLE IF NOT EXISTS media_issues (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    media_type      TEXT NOT NULL DEFAULT 'movie',
    title_id        INTEGER NOT NULL DEFAULT 0,
    episode_id      INTEGER NOT NULL DEFAULT 0,
    rel_path        TEXT NOT NULL DEFAULT '',
    title_name      TEXT NOT NULL DEFAULT '',
    reported_by_id  INTEGER NOT NULL DEFAULT 0,
    reported_by     TEXT NOT NULL DEFAULT '',
    category        TEXT NOT NULL DEFAULT 'playback' CHECK (category IN ('wrong_media', 'missing_audio', 'bad_subtitles', 'playback', 'corrupt_file', 'wrong_metadata', 'other')),
    description     TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'in_progress', 'resolved', 'dismissed')),
    resolution_note TEXT NOT NULL DEFAULT '',
    resolved_by     TEXT NOT NULL DEFAULT '',
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_media_issues_status ON media_issues(status, id DESC);
CREATE INDEX IF NOT EXISTS idx_media_issues_reporter ON media_issues(reported_by_id, id DESC);

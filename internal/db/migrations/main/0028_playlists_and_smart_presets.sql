-- Custom cross-show user playlists, smart collection presets, and sanitized in-DB subtitle uploads
CREATE TABLE IF NOT EXISTS user_playlists (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id           INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name              TEXT NOT NULL,
    description       TEXT NOT NULL DEFAULT '',
    smart_filter_json TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_user_playlists_user_updated ON user_playlists(user_id, updated_at DESC);

CREATE TABLE IF NOT EXISTS user_playlist_items (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    playlist_id INTEGER NOT NULL REFERENCES user_playlists(id) ON DELETE CASCADE,
    position    INTEGER NOT NULL DEFAULT 0,
    media_type  TEXT NOT NULL DEFAULT 'movie',
    title_id    INTEGER NOT NULL DEFAULT 0,
    episode_id  INTEGER NOT NULL DEFAULT 0,
    rel_path    TEXT NOT NULL DEFAULT '',
    root_id     TEXT NOT NULL DEFAULT '',
    added_at    TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_user_playlist_items_pos ON user_playlist_items(playlist_id, position ASC);

CREATE TABLE IF NOT EXISTS user_uploaded_subtitles (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    root_id        TEXT NOT NULL DEFAULT '',
    media_rel_path TEXT NOT NULL,
    lang           TEXT NOT NULL DEFAULT 'en',
    label          TEXT NOT NULL DEFAULT '',
    vtt_content    TEXT NOT NULL,
    created_at     TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_user_uploaded_subtitles_media ON user_uploaded_subtitles(root_id, media_rel_path);
CREATE INDEX IF NOT EXISTS idx_user_uploaded_subtitles_user ON user_uploaded_subtitles(user_id, id DESC);

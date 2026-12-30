-- Library folders (roots). The main folder (is_main = 1) mirrors the general media_dir setting;
-- file rows with a NULL root_id live in their title's folder, or the main folder when unassigned.
CREATE TABLE IF NOT EXISTS library_roots (
    id          TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 32),
    label       TEXT NOT NULL DEFAULT '',
    path        TEXT NOT NULL,
    media_kind  TEXT NOT NULL DEFAULT 'any' CHECK (media_kind IN ('any', 'movie', 'tv')),
    is_main     INTEGER NOT NULL DEFAULT 0 CHECK (is_main IN (0, 1)),
    revision    INTEGER NOT NULL DEFAULT 1,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_library_roots_path ON library_roots(path);
CREATE UNIQUE INDEX IF NOT EXISTS ux_library_roots_main ON library_roots(is_main) WHERE is_main = 1;

CREATE TABLE IF NOT EXISTS library_root_config (
    singleton             INTEGER PRIMARY KEY CHECK (singleton = 1),
    default_movie_root_id TEXT NOT NULL REFERENCES library_roots(id) ON DELETE RESTRICT,
    default_tv_root_id    TEXT NOT NULL REFERENCES library_roots(id) ON DELETE RESTRICT,
    revision              INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE IF NOT EXISTS title_locations (
    title_id    INTEGER PRIMARY KEY REFERENCES titles(id) ON DELETE CASCADE,
    root_id     TEXT NOT NULL REFERENCES library_roots(id) ON DELETE RESTRICT,
    folder_rel  TEXT NOT NULL DEFAULT '',
    source      TEXT NOT NULL CHECK (source IN ('existing', 'scanner', 'default', 'owner')),
    revision    INTEGER NOT NULL DEFAULT 1,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_title_locations_root ON title_locations(root_id, title_id);

CREATE TABLE IF NOT EXISTS season_locations (
    title_id      INTEGER NOT NULL REFERENCES title_locations(title_id) ON DELETE CASCADE,
    season_number INTEGER NOT NULL CHECK (season_number >= 0),
    folder_rel    TEXT NOT NULL,
    PRIMARY KEY (title_id, season_number)
);

ALTER TABLE slots ADD COLUMN root_id TEXT REFERENCES library_roots(id) ON DELETE RESTRICT;
ALTER TABLE episodes ADD COLUMN root_id TEXT REFERENCES library_roots(id) ON DELETE RESTRICT;
ALTER TABLE channel_items ADD COLUMN root_id TEXT REFERENCES library_roots(id) ON DELETE RESTRICT;
ALTER TABLE library_trash ADD COLUMN root_id TEXT REFERENCES library_roots(id) ON DELETE RESTRICT;

CREATE INDEX IF NOT EXISTS idx_slots_root_file ON slots(root_id, file_path) WHERE root_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_episodes_root_file ON episodes(root_id, file_path) WHERE root_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_channel_items_root_file ON channel_items(root_id, file_path) WHERE root_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_library_trash_root ON library_trash(root_id) WHERE root_id IS NOT NULL;

ALTER TABLE users ADD COLUMN can_view_photos INTEGER NOT NULL DEFAULT 0;
UPDATE users SET can_view_photos = 1 WHERE role = 'owner';
ALTER TABLE user_invites ADD COLUMN can_view_photos INTEGER NOT NULL DEFAULT 0;

CREATE TABLE library_roots_next (
    id           TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 32),
    label        TEXT NOT NULL DEFAULT '',
    path         TEXT NOT NULL,
    media_kind   TEXT NOT NULL DEFAULT 'any' CHECK (media_kind IN ('any', 'movie', 'tv', 'photos')),
    is_main      INTEGER NOT NULL DEFAULT 0 CHECK (is_main IN (0, 1)),
    revision     INTEGER NOT NULL DEFAULT 1,
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL,
    mount_dev_id TEXT NOT NULL DEFAULT ''
);

INSERT INTO library_roots_next (id, label, path, media_kind, is_main, revision, created_at, updated_at, mount_dev_id)
SELECT id, label, path, media_kind, is_main, revision, created_at, updated_at, COALESCE(mount_dev_id, '')
FROM library_roots;

DROP TABLE library_roots;
ALTER TABLE library_roots_next RENAME TO library_roots;

CREATE UNIQUE INDEX IF NOT EXISTS ux_library_roots_path ON library_roots(path);
CREATE UNIQUE INDEX IF NOT EXISTS ux_library_roots_main ON library_roots(is_main) WHERE is_main = 1;

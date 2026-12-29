-- Per-user opt-in media download permission (off by default for non-owners)
-- and per-pass / per-peer Exchange download permission (off by default).
ALTER TABLE users ADD COLUMN can_download INTEGER NOT NULL DEFAULT 0;
UPDATE users SET can_download = 1 WHERE role = 'owner';

ALTER TABLE exchange_passes ADD COLUMN allow_downloads INTEGER NOT NULL DEFAULT 0;
ALTER TABLE exchange_peers ADD COLUMN allow_downloads INTEGER NOT NULL DEFAULT 0;
ALTER TABLE exchange_peers ADD COLUMN remote_allow_downloads INTEGER NOT NULL DEFAULT 0;

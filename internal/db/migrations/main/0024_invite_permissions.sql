-- Allow invite links to pre-configure full Plex-style user permissions and trial expiry.
ALTER TABLE user_invites ADD COLUMN can_stream_ondemand INTEGER NOT NULL DEFAULT 0;
ALTER TABLE user_invites ADD COLUMN can_download INTEGER NOT NULL DEFAULT 0;
ALTER TABLE user_invites ADD COLUMN max_streams INTEGER NOT NULL DEFAULT 0;
ALTER TABLE user_invites ADD COLUMN quota_period TEXT NOT NULL DEFAULT 'weekly';
ALTER TABLE user_invites ADD COLUMN account_expires_days INTEGER NOT NULL DEFAULT 0;

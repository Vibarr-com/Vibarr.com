-- Persist whether a URL-backed IPTV playlist ever resolved to a public origin so
-- DNS rebinding cannot toggle a public playlist into LAN/loopback access later.
ALTER TABLE iptv_playlists ADD COLUMN is_public INTEGER NOT NULL DEFAULT 0;

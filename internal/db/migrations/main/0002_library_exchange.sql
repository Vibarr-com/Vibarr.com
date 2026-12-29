-- Owner-to-owner server library exchange passes (single-use cryptographic pairing invites)
CREATE TABLE IF NOT EXISTS exchange_passes (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    token_hash        TEXT NOT NULL UNIQUE,
    verification_code TEXT NOT NULL,
    label             TEXT NOT NULL DEFAULT '',
    server_name       TEXT NOT NULL DEFAULT '',
    server_url        TEXT NOT NULL DEFAULT '',
    share_movies      INTEGER NOT NULL DEFAULT 1,
    share_tv          INTEGER NOT NULL DEFAULT 1,
    max_streams       INTEGER NOT NULL DEFAULT 2,
    expires_at        TEXT NOT NULL,
    used_at           TEXT NOT NULL DEFAULT '',
    used_by_peer_id   INTEGER NOT NULL DEFAULT 0,
    revoked_at        TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_exchange_passes_expires ON exchange_passes(expires_at);

-- Connected owner-to-owner peer Vibarr servers
CREATE TABLE IF NOT EXISTS exchange_peers (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    peer_uuid            TEXT NOT NULL UNIQUE,
    name                 TEXT NOT NULL,
    base_url             TEXT NOT NULL DEFAULT '',
    allow_private_net    INTEGER NOT NULL DEFAULT 0,
    verification_code    TEXT NOT NULL DEFAULT '',
    direction            TEXT NOT NULL DEFAULT 'bidirectional',
    share_movies         INTEGER NOT NULL DEFAULT 1,
    share_tv             INTEGER NOT NULL DEFAULT 1,
    share_paused         INTEGER NOT NULL DEFAULT 0,
    max_streams          INTEGER NOT NULL DEFAULT 2,
    inbound_token_hash   TEXT NOT NULL DEFAULT '',
    outbound_token       TEXT NOT NULL DEFAULT '',
    mutual_status        TEXT NOT NULL DEFAULT 'none',
    pending_mutual_url   TEXT NOT NULL DEFAULT '',
    pending_mutual_token TEXT NOT NULL DEFAULT '',
    last_status          TEXT NOT NULL DEFAULT 'unknown',
    last_ping_ms         INTEGER NOT NULL DEFAULT 0,
    last_seen_at         TEXT NOT NULL DEFAULT '',
    last_error           TEXT NOT NULL DEFAULT '',
    remote_movies_count  INTEGER NOT NULL DEFAULT 0,
    remote_tv_count      INTEGER NOT NULL DEFAULT 0,
    created_at           TEXT NOT NULL,
    updated_at           TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_exchange_peers_inbound_hash ON exchange_peers(inbound_token_hash);

-- Scoped watch-only companion devices (Apple iOS / iPadOS / tvOS / macOS and web clients)
CREATE TABLE IF NOT EXISTS watch_devices (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id       INTEGER NOT NULL,
    device_name   TEXT NOT NULL,
    platform      TEXT NOT NULL DEFAULT 'apple',
    app_version   TEXT NOT NULL DEFAULT '',
    token_prefix  TEXT NOT NULL,
    token_hash    TEXT NOT NULL UNIQUE,
    last_ip       TEXT NOT NULL DEFAULT '',
    last_seen_at  TEXT NOT NULL DEFAULT '',
    revoked_at    TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_watch_devices_user ON watch_devices(user_id);

-- Short-lived pairing codes for QR scan (iOS/iPadOS) and 6-char Quick Connect (Apple TV / tvOS)
CREATE TABLE IF NOT EXISTS watch_pair_codes (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    mode          TEXT NOT NULL DEFAULT 'qr',
    code_hash     TEXT NOT NULL UNIQUE,
    display_code  TEXT NOT NULL DEFAULT '',
    user_id       INTEGER NOT NULL DEFAULT 0,
    device_name   TEXT NOT NULL DEFAULT '',
    platform      TEXT NOT NULL DEFAULT 'apple',
    status        TEXT NOT NULL DEFAULT 'pending',
    issued_token  TEXT NOT NULL DEFAULT '',
    expires_at    TEXT NOT NULL,
    created_at    TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_watch_pair_codes_expires ON watch_pair_codes(expires_at);
CREATE INDEX IF NOT EXISTS idx_watch_pair_codes_display ON watch_pair_codes(mode, display_code);

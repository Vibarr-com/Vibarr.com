-- Indexer attribution & daily win-rate telemetry, plus just-in-time pilot season high-water marks
ALTER TABLE downloads ADD COLUMN indexer_id INTEGER NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS idx_downloads_indexer_id ON downloads(indexer_id) WHERE indexer_id > 0;

CREATE TABLE IF NOT EXISTS indexer_daily_stats (
    indexer_id     INTEGER NOT NULL REFERENCES indexers(id) ON DELETE CASCADE,
    stat_day       TEXT NOT NULL,
    queries_count  INTEGER NOT NULL DEFAULT 0,
    failures_count INTEGER NOT NULL DEFAULT 0,
    grabs_count    INTEGER NOT NULL DEFAULT 0,
    imports_count  INTEGER NOT NULL DEFAULT 0,
    import_fails   INTEGER NOT NULL DEFAULT 0,
    total_ms       INTEGER NOT NULL DEFAULT 0,
    updated_at     TEXT NOT NULL,
    PRIMARY KEY (indexer_id, stat_day)
);

CREATE INDEX IF NOT EXISTS idx_indexer_daily_stats_day ON indexer_daily_stats(stat_day);

CREATE TABLE IF NOT EXISTS pilot_prefetch_state (
    title_id           INTEGER NOT NULL REFERENCES titles(id) ON DELETE CASCADE,
    season_number      INTEGER NOT NULL,
    triggered_by_ep_id INTEGER NOT NULL DEFAULT 0,
    triggered_at       TEXT NOT NULL,
    PRIMARY KEY (title_id, season_number)
);

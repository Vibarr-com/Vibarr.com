-- Covering indexes for the per-title slot and episode status counts on the Home page.
CREATE INDEX IF NOT EXISTS idx_slots_title_status ON slots(title_id, status);
CREATE INDEX IF NOT EXISTS idx_episodes_title_status_air ON episodes(title_id, status, air_date);

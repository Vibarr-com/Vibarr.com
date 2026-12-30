-- Indexes for the lists and counts that slow down first on a large library.
CREATE INDEX IF NOT EXISTS idx_watch_history_user_started ON watch_history(user_id, started_at);
CREATE INDEX IF NOT EXISTS idx_requests_status_user ON requests(status, user_id);
CREATE INDEX IF NOT EXISTS idx_downloads_final_files ON downloads(final_root_id, final_path, state) WHERE final_path != '';

-- Title and year searches scan this index instead of every title row with its overview.
CREATE INDEX IF NOT EXISTS idx_titles_media_id_title_year ON titles(media_type, id DESC, title, year);

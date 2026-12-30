-- Persist the immutable destination library root ID alongside downloads.final_path so
-- Download History keeps accurate multi-root identity even if catalog links are later cleared.
ALTER TABLE downloads ADD COLUMN final_root_id TEXT NOT NULL DEFAULT '';

UPDATE downloads
SET final_root_id = COALESCE(
    NULLIF((SELECT s.root_id FROM slots s WHERE s.id = downloads.slot_id), ''),
    NULLIF((SELECT e.root_id FROM episodes e WHERE e.id = downloads.episode_id), ''),
    NULLIF((SELECT tl.root_id FROM title_locations tl WHERE tl.title_id = downloads.title_id), ''),
    (SELECT lr.id FROM library_roots lr WHERE lr.is_main = 1 LIMIT 1),
    ''
)
WHERE final_path <> '' AND final_root_id = '';

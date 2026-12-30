-- Record the movie slot ID on recycle-bin rows so restoring a multi-slot movie
-- re-attaches each file to its original version slot instead of the lowest-id slot.
ALTER TABLE library_trash ADD COLUMN slot_id INTEGER NOT NULL DEFAULT 0;

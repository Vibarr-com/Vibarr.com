-- History filtered by one event type reads newest first without sorting every matching row.
CREATE INDEX IF NOT EXISTS idx_events_type_id ON events(type, id);

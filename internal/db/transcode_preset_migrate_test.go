package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestLegacyTranscodeJobsAcceptAnyPresetAfterOpen(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "legacy.db")
	legacy, err := sql.Open("sqlite", mainPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	legacyDDL := `
	CREATE TABLE transcode_jobs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		job_id INTEGER NOT NULL DEFAULT 0,
		rel_path TEXT NOT NULL,
		output_rel_path TEXT NOT NULL DEFAULT '',
		preset_id TEXT NOT NULL CHECK (preset_id IN ('1080p-hevc-direct','1080p-h264-compat','audio-aac-remux','strip-non-english')),
		hw_request TEXT NOT NULL DEFAULT 'auto' CHECK (hw_request IN ('auto','software','videotoolbox','nvenc','qsv','vaapi')),
		encoder_used TEXT NOT NULL DEFAULT '',
		options_json TEXT NOT NULL DEFAULT '{}',
		replace_original INTEGER NOT NULL DEFAULT 0 CHECK (replace_original IN (0,1)),
		state TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','running','completed','failed','cancelled')),
		progress_pct REAL NOT NULL DEFAULT 0,
		fps REAL NOT NULL DEFAULT 0,
		speed REAL NOT NULL DEFAULT 0,
		eta_s INTEGER NOT NULL DEFAULT 0,
		size_before_bytes INTEGER NOT NULL DEFAULT 0,
		size_after_bytes INTEGER NOT NULL DEFAULT 0,
		error TEXT NOT NULL DEFAULT '',
		requested_by INTEGER NOT NULL DEFAULT 0,
		started_at TEXT NOT NULL DEFAULT '',
		finished_at TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);
	CREATE INDEX idx_transcode_jobs_state ON transcode_jobs(state, created_at);
	CREATE UNIQUE INDEX ux_transcode_active_path ON transcode_jobs(rel_path) WHERE state IN ('queued','running');
	INSERT INTO transcode_jobs (id, rel_path, preset_id, state, size_before_bytes, created_at, updated_at)
	VALUES (41, 'movies/old.mkv', '1080p-hevc-direct', 'completed', 12345, '2026-12-01T10:00:00Z', '2026-12-01T11:00:00Z');
	`
	if _, err := legacy.Exec(legacyDDL); err != nil {
		t.Fatalf("seed legacy transcode_jobs: %v", err)
	}
	_ = legacy.Close()

	dbm, err := Open(mainPath, filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open on legacy DB: %v", err)
	}
	defer dbm.Close()
	ctx := context.Background()

	var state string
	var size int64
	if err := dbm.Main.QueryRowContext(ctx, "SELECT state, size_before_bytes FROM transcode_jobs WHERE id = 41").Scan(&state, &size); err != nil || state != "completed" || size != 12345 {
		t.Fatalf("legacy row not preserved: state=%q size=%d err=%v", state, size, err)
	}
	insert := func(rel, preset string) error {
		return dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO transcode_jobs (rel_path, preset_id, created_at, updated_at) VALUES (?, ?, '2026-12-02T10:00:00Z', '2026-12-02T10:00:00Z')", rel, preset)
			return err
		})
	}
	if err := insert("movies/a.mkv", "1080p-av1-compact"); err != nil {
		t.Fatalf("AV1 preset still rejected after migration: %v", err)
	}
	if err := insert("movies/b.mkv", "custom-archive-mkv"); err != nil {
		t.Fatalf("custom preset still rejected after migration: %v", err)
	}
	var newID int64
	if err := dbm.Main.QueryRowContext(ctx, "SELECT MAX(id) FROM transcode_jobs").Scan(&newID); err != nil || newID <= 41 {
		t.Fatalf("ids must keep counting past the preserved rows, got %d err=%v", newID, err)
	}
	if err := insert("movies/a.mkv", "1080p-hevc-direct"); err == nil {
		t.Fatal("a second active job for the same file must still be rejected")
	}
	if err := applyMainSchema(ctx, dbm.Main, mainSchema); err != nil {
		t.Fatalf("second applyMainSchema failed: %v", err)
	}
}

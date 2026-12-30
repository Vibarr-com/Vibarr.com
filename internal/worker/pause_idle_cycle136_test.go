package worker

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/creators"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/media"
)

func TestPausedEngineBlocksTranscodeAndArchiveClaimsAndDetectsQueuedTranscodes(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	q := jobs.NewQueue(dbm)
	eng := NewEngine(dbm, q, nil, nil, nil, nil, dir)
	eng.SetCreators(creators.NewService(dbm))
	eng.SetTranscoder(media.NewTranscodeStore(dbm), media.Runner{})
	ctx := context.Background()

	// Idle state: hasQueuedTranscodes must return false (prevents idle GPU/SQLite polling).
	if eng.hasQueuedTranscodes(ctx) {
		t.Fatalf("expected hasQueuedTranscodes=false when queue is empty")
	}

	// Enqueue one transcode job and one creator archive job.
	if _, err := q.Enqueue(ctx, "media.transcode", map[string]any{"origin": "api.transcodes", "transcode_id": 1}, 1, "tc:1"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Enqueue(ctx, "channel.sync", map[string]any{"origin": "api.channels", "title_id": 1}, 1, "ch:1"); err != nil {
		t.Fatal(err)
	}
	if !eng.hasQueuedTranscodes(ctx) {
		t.Fatalf("expected hasQueuedTranscodes=true after enqueuing media.transcode")
	}

	// Pause engine (e.g., safe DB restore): NEITHER lane may claim jobs!
	eng.Pause()
	if eng.ProcessOneTranscode(ctx) {
		t.Fatalf("ProcessOneTranscode must not claim jobs while engine is paused")
	}
	if eng.ProcessOneArchive(ctx) {
		t.Fatalf("ProcessOneArchive must not claim jobs while engine is paused")
	}

	// Both jobs must still be 'queued' untouched in SQLite.
	var queuedCnt int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM jobs WHERE state = 'queued'").Scan(&queuedCnt); err != nil {
		t.Fatal(err)
	}
	if queuedCnt != 2 {
		t.Fatalf("expected both jobs to remain queued while paused, got %d", queuedCnt)
	}

	// Resume clears pause and allows claiming again.
	eng.Resume()
	if eng.IsPaused() {
		t.Fatalf("expected IsPaused=false after Resume")
	}
	if !eng.ProcessOneTranscode(ctx) {
		t.Fatalf("expected ProcessOneTranscode to claim queued job after Resume")
	}
}

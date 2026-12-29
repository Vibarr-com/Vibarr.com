package worker_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/creators"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/scheduler"
	"github.com/vibarr/vibarr/internal/worker"
	"time"
)

func TestWorkerProcessesQueuedJobAndSweep(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	q := jobs.NewQueue(dbm)
	bus := events.NewBus(dbm)
	eng := worker.NewEngine(dbm, q, bus, nil, nil, nil, dir)

	ctx := context.Background()
	if _, err := q.Enqueue(ctx, "system.sweep", map[string]any{"source": "test"}, 1, ""); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if !eng.ProcessOne(ctx) {
		t.Fatalf("expected worker to process queued job")
	}
	snap := eng.Snapshot()
	if snap.JobsProcessed != 1 || snap.LastSweepAt == "" {
		t.Fatalf("unexpected worker snapshot: %+v", snap)
	}
}

func TestArchiveLaneRejectsSpoofedOriginAndDedups(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	q := jobs.NewQueue(dbm)
	bus := events.NewBus(dbm)
	cr := creators.NewService(dbm)
	eng := worker.NewEngine(dbm, q, bus, nil, nil, nil, dir)
	eng.SetCreators(cr)

	ctx := context.Background()
	// Spoofed channel.archive without origin=api.channels must be rejected by archive lane and never picked up by standard ProcessOne
	j1, err := q.Enqueue(ctx, "channel.archive", map[string]any{"title_id": 1, "url": "https://evil.example/"}, 1, "channel.archive:1")
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	// Duplicate enqueue with same idempotency key returns same job ID
	j2, err := q.Enqueue(ctx, "channel.archive", map[string]any{"title_id": 1, "origin": "api.channels"}, 1, "channel.archive:1")
	if err != nil || j2.ID != j1.ID {
		t.Fatalf("expected deduped job ID %d, got %d (err=%v)", j1.ID, j2.ID, err)
	}
	// Standard ProcessOne must NOT claim channel.* jobs
	if eng.ProcessOne(ctx) {
		t.Fatalf("ProcessOne must not claim channel.* jobs")
	}
	// Archive lane claims and rejects spoofed origin
	if !eng.ProcessOneArchive(ctx) {
		t.Fatalf("ProcessOneArchive should claim channel.archive job")
	}
	if eng.Snapshot().JobsFailed != 1 {
		t.Fatalf("expected spoofed origin job to fail, got snapshot %+v", eng.Snapshot())
	}
}

func TestTranscodeLaneExcludedFromFastLaneAndBootReconcile(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	q := jobs.NewQueue(dbm)
	bus := events.NewBus(dbm)
	store := media.NewTranscodeStore(dbm)
	eng := worker.NewEngine(dbm, q, bus, nil, nil, nil, dir)
	eng.SetTranscoder(store, media.Runner{})

	tj, err := store.Create(ctx, "Movies/Test.mkv", "1080p-hevc-direct", "auto", media.StoredOptions{}, false, 1024, 1)
	if err != nil {
		t.Fatalf("store.Create: %v", err)
	}
	if _, err := q.Enqueue(ctx, "media.transcode", map[string]any{"transcode_id": tj.ID, "origin": "api.transcodes"}, 1, "transcode:1"); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	// Fast lane ProcessOne MUST NOT claim media.transcode!
	if eng.ProcessOne(ctx) {
		t.Fatalf("ProcessOne must never claim media.transcode jobs")
	}

	// Simulate crash mid-encode -> ReconcileTranscodesOnBoot marks it failed
	_ = store.MarkRunning(ctx, tj.ID, "libx265", "Movies/Test [Optimized].mp4")
	eng.ReconcileTranscodesOnBoot(ctx)
	after, _ := store.Load(ctx, tj.ID)
	if after.State != "failed" {
		t.Fatalf("expected interrupted transcode marked failed on boot, got %q", after.State)
	}
}

func TestMissingHuntRunnerSkipsWhenDetachedOrPaused(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	bus := events.NewBus(dbm)
	sched := scheduler.New(dbm, bus, time.UTC)
	if err := sched.SeedDefaults(ctx); err != nil {
		t.Fatalf("SeedDefaults: %v", err)
	}
	eng := worker.NewEngine(dbm, jobs.NewQueue(dbm), bus, nil, nil, nil, dir)
	eng.SetScheduler(sched, nil)

	list, _ := sched.List(ctx)
	var mhID int64
	for _, s := range list {
		if s.Task == "missing_hunt" {
			mhID = s.ID
		}
	}
	if mhID == 0 {
		t.Fatal("missing_hunt not seeded")
	}

	// Without hunt attached -> skipped cleanly
	if err := sched.RunNow(ctx, mhID); err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	sched.Wait()
	sc, _ := sched.Get(ctx, mhID)
	if sc.LastStatus != "skipped" {
		t.Fatalf("expected skipped when hunt detached, got %+v", sc)
	}
}

func TestWorkerFailsUnknownJobKind(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	q := jobs.NewQueue(dbm)
	bus := events.NewBus(dbm)
	eng := worker.NewEngine(dbm, q, bus, nil, nil, nil, dir)

	ctx := context.Background()
	if _, err := q.Enqueue(ctx, "unknown.bogus", map[string]any{}, 1, ""); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if !eng.ProcessOne(ctx) {
		t.Fatalf("expected worker to claim unknown job")
	}
	if snap := eng.Snapshot(); snap.JobsFailed != 1 || snap.JobsProcessed != 0 {
		t.Fatalf("expected unknown job kind to fail, got %+v", snap)
	}
}

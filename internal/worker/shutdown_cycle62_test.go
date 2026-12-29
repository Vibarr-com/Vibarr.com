package worker_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/worker"
)

func TestShutdownWaitsForLanesAfterCancel(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	eng := worker.NewEngine(dbm, jobs.NewQueue(dbm), events.NewBus(dbm), nil, nil, nil, dir)
	ctx, cancel := context.WithCancel(context.Background())
	eng.Start(ctx)
	time.Sleep(50 * time.Millisecond)
	cancel()
	if !eng.Shutdown(5 * time.Second) {
		t.Fatal("worker lanes did not stop after context cancel")
	}
	if eng.Snapshot().Running {
		// runJobLoop flips Running=false on exit; a completed Shutdown means it has returned.
		t.Fatal("job loop still reports running after Shutdown")
	}
}

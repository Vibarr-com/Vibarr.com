package scheduler_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/scheduler"
)

// A server stop (base context cancelled) must cancel in-flight task runs instead of
// letting them (and any child process they own) run until their own timeout.
func TestBaseContextCancelStopsInflightRun(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	eng := scheduler.New(dbm, nil, time.UTC)
	base, stop := context.WithCancel(ctx)
	eng.SetBaseContext(base)

	started := make(chan struct{})
	eng.Register("disk_sweep", func(rctx context.Context, _ map[string]any) (string, bool, error) {
		close(started)
		<-rctx.Done()
		return "", false, rctx.Err()
	}, time.Hour)
	if err := eng.SeedDefaults(ctx); err != nil {
		t.Fatalf("SeedDefaults: %v", err)
	}
	list, _ := eng.List(ctx)
	var id int64
	for _, s := range list {
		if s.Task == "disk_sweep" {
			id = s.ID
		}
	}
	if err := eng.RunNow(ctx, id); err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	<-started
	stop()

	done := make(chan struct{})
	go func() { eng.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight run was not cancelled by base context")
	}
	sc, _ := eng.Get(ctx, id)
	if sc.LastStatus != "error" || sc.RunningUntil != "" {
		t.Fatalf("expected error status with cleared lease, got status=%q running_until=%q", sc.LastStatus, sc.RunningUntil)
	}
}

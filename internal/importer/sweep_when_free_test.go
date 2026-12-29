package importer

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSweepWhenFreeWaitsForTheRunningSweep(t *testing.T) {
	e := newImportEnv(t)
	e.imp.sweeping.Store(true)
	go func() {
		time.Sleep(300 * time.Millisecond)
		e.imp.sweeping.Store(false)
	}()
	if _, err := e.imp.SweepWhenFree(context.Background(), 5*time.Second); err != nil {
		t.Fatalf("a sweep asked for while another runs should wait for it, got %v", err)
	}

	e.imp.sweeping.Store(true)
	defer e.imp.sweeping.Store(false)
	start := time.Now()
	if _, err := e.imp.SweepWhenFree(context.Background(), 200*time.Millisecond); !errors.Is(err, ErrSweepRunning) {
		t.Fatalf("after the wait runs out the caller is told a sweep is running, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the wait must be bounded")
	}
}

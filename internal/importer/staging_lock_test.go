package importer

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestHandImportAndCleanupStopWaitingWhenTheRequestEnds(t *testing.T) {
	e := newImportEnv(t)
	e.imp.stagingMu.Lock() // a sweep is in the middle of a long copy
	defer e.imp.stagingMu.Unlock()

	for name, call := range map[string]func(context.Context) error{
		"import": func(ctx context.Context) error {
			_, err := e.imp.ImportByHand(ctx, 1, "")
			return err
		},
		"cleanup": func(ctx context.Context) error {
			_, err := e.imp.StagingCleanup(ctx, t.TempDir(), StagingCleanupInput{IDs: []string{"x"}})
			return err
		},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		done := make(chan error, 1)
		go func() { done <- call(ctx) }()
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: want the request's own end, got %v", name, err)
			}
		case <-time.After(3 * time.Second):
			t.Errorf("%s: still waiting for the running import after the request ended", name)
		}
		cancel()
	}
}

func TestLockStagingGivesUpAfterTheWait(t *testing.T) {
	e := newImportEnv(t)
	e.imp.stagingMu.Lock()
	if err := e.imp.lockStaging(context.Background(), 150*time.Millisecond); !errors.Is(err, ErrBusy) {
		t.Fatalf("want ErrBusy once the wait runs out, got %v", err)
	}
	e.imp.stagingMu.Unlock()
	if err := e.imp.lockStaging(context.Background(), time.Second); err != nil {
		t.Fatalf("a free lock is taken at once, got %v", err)
	}
	e.imp.stagingMu.Unlock()
}

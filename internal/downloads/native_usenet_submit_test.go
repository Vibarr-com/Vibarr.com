package downloads

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

func TestNativeUsenetSubmitRejectsWhenStopped(t *testing.T) {
	srv := nntptest.New()
	files := plainSet(1, 2)
	srv.AddSet("rel", files)
	h := newNativeHarness(t, srv, 1)
	h.svc.native.Close()

	ctx := context.Background()
	id, err := h.svc.native.Submit(ctx, h.cred, "After.Stop", srv.NZB("rel", ""))
	if err == nil || id != "" {
		t.Fatalf("expected Submit to fail after Stop, got id=%q err=%v", id, err)
	}

	h.svc.native.mu.Lock()
	qlen := len(h.svc.native.queue)
	h.svc.native.mu.Unlock()
	if qlen != 0 {
		t.Fatalf("expected empty queue after rejected Submit, got %d", qlen)
	}
	entries, err := os.ReadDir(h.staging)
	if err != nil {
		t.Fatalf("readdir staging: %v", err)
	}
	for _, ent := range entries {
		if ent.Name() != nativeStateDirName {
			t.Fatalf("unexpected staging entry left after stopped Submit: %s", ent.Name())
		}
	}
}

func TestNativeUsenetSubmitCleansUpOnPersistFailure(t *testing.T) {
	srv := nntptest.New()
	files := plainSet(1, 2)
	srv.AddSet("rel", files)
	h := newNativeHarness(t, srv, 1)
	h.svc.native.PauseAll(true)

	h.svc.native.persistJobHook = func(ctx context.Context, job *nativeUsenetJob, nzbBytes []byte) error {
		// Simulate partial state write before failing.
		sdir := h.svc.native.stateDir(ctx)
		_ = os.MkdirAll(sdir, 0o700)
		_ = os.WriteFile(filepath.Join(sdir, job.ExternalID+".nzb"), nzbBytes, 0o600)
		return errors.New("disk full")
	}

	ctx := context.Background()
	id, err := h.svc.native.Submit(ctx, h.cred, "Persist.Fail", srv.NZB("rel", ""))
	if err == nil || id != "" {
		t.Fatalf("expected Submit to fail on persist error, got id=%q err=%v", id, err)
	}

	h.svc.native.mu.Lock()
	qlen := len(h.svc.native.queue)
	h.svc.native.mu.Unlock()
	if qlen != 0 {
		t.Fatalf("expected empty queue after persist failure, got %d", qlen)
	}
	entries, err := os.ReadDir(h.staging)
	if err != nil {
		t.Fatalf("readdir staging: %v", err)
	}
	for _, ent := range entries {
		if ent.Name() != nativeStateDirName {
			t.Fatalf("leaked staging folder after persist failure: %s", ent.Name())
		}
	}
	if stateEntries, err := os.ReadDir(h.stateDir()); err == nil {
		for _, ent := range stateEntries {
			if ent.Name() != nativeEngineStateFile {
				t.Fatalf("leaked state file after persist failure: %s", ent.Name())
			}
		}
	}
}

func TestNativeUsenetSubmitCleansUpOnConcurrentStop(t *testing.T) {
	srv := nntptest.New()
	files := plainSet(1, 2)
	srv.AddSet("rel", files)
	h := newNativeHarness(t, srv, 1)
	h.svc.native.PauseAll(true)

	h.svc.native.persistJobHook = func(ctx context.Context, job *nativeUsenetJob, nzbBytes []byte) error {
		if err := h.svc.native.writeJobState(ctx, job, h.svc.native.snapshotJob(job), nzbBytes); err != nil {
			return err
		}
		h.svc.native.mu.Lock()
		h.svc.native.stopped = true
		h.svc.native.mu.Unlock()
		return nil
	}

	ctx := context.Background()
	id, err := h.svc.native.Submit(ctx, h.cred, "Concurrent.Stop", srv.NZB("rel", ""))
	if err == nil || id != "" {
		t.Fatalf("expected Submit to fail on concurrent Stop, got id=%q err=%v", id, err)
	}

	h.svc.native.mu.Lock()
	qlen := len(h.svc.native.queue)
	h.svc.native.mu.Unlock()
	if qlen != 0 {
		t.Fatalf("expected empty queue after concurrent Stop, got %d", qlen)
	}
	entries, err := os.ReadDir(h.staging)
	if err != nil {
		t.Fatalf("readdir staging: %v", err)
	}
	for _, ent := range entries {
		if ent.Name() != nativeStateDirName {
			t.Fatalf("leaked staging folder after concurrent Stop: %s", ent.Name())
		}
	}
	if stateEntries, err := os.ReadDir(h.stateDir()); err == nil {
		for _, ent := range stateEntries {
			if ent.Name() != nativeEngineStateFile {
				t.Fatalf("leaked state file after concurrent Stop: %s", ent.Name())
			}
		}
	}
}

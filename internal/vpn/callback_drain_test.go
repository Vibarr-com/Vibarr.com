package vpn

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestGuardDrainCallbacksWaitsForInflightAndBlocksNewAdmission(t *testing.T) {
	g := NewGuard(nil, nil, nil)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	g.SetOnForwardedPort(func(ctx context.Context, port int) {
		n := calls.Add(1)
		if n == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	})

	cfg := Config{PortForwarding: true}
	g.mu.Lock()
	g.maybeNotifyForwardedPortLocked(context.Background(), cfg, 45123)
	g.mu.Unlock()

	<-started

	drained := make(chan struct{})
	go func() {
		g.DrainCallbacks()
		close(drained)
	}()

	// DrainCallbacks cancels cbCtx, allowing the blocked callback to exit cleanly.
	select {
	case <-drained:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("DrainCallbacks did not cancel and drain in-flight forwarded-port callback")
	}

	// While drained, new callbacks must be refused and lastFwdPort must NOT advance.
	g.mu.Lock()
	g.maybeNotifyForwardedPortLocked(context.Background(), cfg, 45124)
	g.mu.Unlock()
	if calls.Load() != 1 {
		t.Fatalf("callback admitted while drained: calls=%d", calls.Load())
	}

	// After ResumeCallbacks, the skipped port change can run normally.
	g.ResumeCallbacks()
	g.mu.Lock()
	g.maybeNotifyForwardedPortLocked(context.Background(), cfg, 45124)
	g.mu.Unlock()
	g.DrainCallbacks()
	if calls.Load() != 2 {
		t.Fatalf("callback did not run after ResumeCallbacks: calls=%d", calls.Load())
	}
}

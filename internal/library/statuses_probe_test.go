package library

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// A share that never answers must cost one waiting probe, not one more per listing.
func TestStatusesDoesNotStackProbesOnHungFolder(t *testing.T) {
	f := newFixture(t)
	f.svc.opts.ProbeTimeout = 20 * time.Millisecond
	ctx := context.Background()
	if _, err := f.svc.MainRoot(ctx); err != nil {
		t.Fatal(err)
	}

	var started atomic.Int64
	release := make(chan struct{})
	prev := probeRootHook
	probeRootHook = func(r RootFolder) RootStatus {
		started.Add(1)
		<-release
		return prev(r)
	}
	t.Cleanup(func() { probeRootHook = prev })

	for i := 0; i < 5; i++ {
		sts, err := f.svc.Statuses(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(sts) != 1 || sts[0].Online || sts[0].Problem == "" {
			t.Fatalf("listing %d: hung folder reported as %+v", i, sts)
		}
	}
	if n := started.Load(); n != 1 {
		t.Fatalf("probes started for one hung folder = %d, want 1", n)
	}

	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.svc.opts.ProbeTimeout = time.Second
		sts, err := f.svc.Statuses(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if sts[0].Online {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("folder never came back online: %+v", sts[0])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

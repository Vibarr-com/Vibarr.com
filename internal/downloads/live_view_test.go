package downloads

import (
	"context"
	"sync"
	"testing"
	"time"
)

func cachedLiveView(svc *Service) (time.Time, time.Duration) {
	svc.liveView.mu.Lock()
	defer svc.liveView.mu.Unlock()
	return svc.liveView.fetchedAt, svc.liveView.ttl
}

func TestLiveViewTTLIsShortWhileTransfersRun(t *testing.T) {
	for _, tc := range []struct {
		items []LiveQueueItem
		want  time.Duration
	}{
		{nil, liveViewIdleTTL},
		{[]LiveQueueItem{{State: "paused"}, {State: "completed"}}, liveViewIdleTTL},
		{[]LiveQueueItem{{State: "paused"}, {State: "downloading"}}, liveViewActiveTTL},
		{[]LiveQueueItem{{State: "queued"}}, liveViewActiveTTL},
		{[]LiveQueueItem{{State: "seeding", UploadKBps: 40}}, liveViewActiveTTL},
		{[]LiveQueueItem{{State: "stalled", SpeedKBps: 1}}, liveViewActiveTTL},
	} {
		if got := liveViewTTL(tc.items); got != tc.want {
			t.Errorf("liveViewTTL(%+v) = %v, want %v", tc.items, got, tc.want)
		}
	}
	if liveViewActiveTTL != 2*time.Second || liveViewIdleTTL != 5*time.Second {
		t.Fatalf("live view TTLs = %v active / %v idle, want 2s / 5s", liveViewActiveTTL, liveViewIdleTTL)
	}
}

func TestSharedLiveViewIsSharedReusedAndRefreshedAfterAControlAction(t *testing.T) {
	dbm := openRoutingDB(t, t.TempDir())
	svc := newRoutingService(t, dbm)
	ctx := context.Background()
	p := mustAddProvider(t, svc, "Provider")

	idle := svc.SharedLiveView(ctx)
	if len(idle.Items) != 0 || len(idle.Errors) != 0 {
		t.Fatalf("empty queue view = %+v", idle)
	}
	at, ttl := cachedLiveView(svc)
	if at.IsZero() || ttl != liveViewIdleTTL {
		t.Fatalf("idle view cached at %v for %v, want the idle TTL", at, ttl)
	}

	if _, _, err := grabUsenet(svc, 1); err != nil {
		t.Fatal(err)
	}
	if again := svc.SharedLiveView(ctx); len(again.Items) != 0 {
		t.Fatal("a fresh cached view must be reused, not re-polled")
	}

	if _, err := svc.ControlBulk(ctx, p.ID, "pause_all"); err != nil {
		t.Fatalf("ControlBulk: %v", err)
	}
	var wg sync.WaitGroup
	views := make([]LiveView, 10)
	for i := range views {
		wg.Add(1)
		go func() {
			defer wg.Done()
			views[i] = svc.SharedLiveView(ctx)
		}()
	}
	wg.Wait()
	for i, v := range views {
		if len(v.Items) != 1 || !v.Items[0].Paused {
			t.Fatalf("viewer %d after a control action got %+v, want the one paused job", i, v.Items)
		}
	}
	at2, ttl2 := cachedLiveView(svc)
	if !at2.After(at) || ttl2 != liveViewIdleTTL {
		t.Fatalf("view after a control action cached at %v for %v", at2, ttl2)
	}
	_ = svc.SharedLiveView(ctx)
	if at3, _ := cachedLiveView(svc); !at3.Equal(at2) {
		t.Fatal("ten viewers and one more must share one read")
	}
}

func TestSharedLiveViewServesAViewerThatAlreadyLeft(t *testing.T) {
	dbm := openRoutingDB(t, t.TempDir())
	svc := newRoutingService(t, dbm)
	mustAddProvider(t, svc, "Provider")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	view := svc.SharedLiveView(ctx)
	if len(view.Errors) != 0 {
		t.Fatalf("a cancelled viewer must not abort the shared read: %v", view.Errors)
	}
	if at, _ := cachedLiveView(svc); at.IsZero() {
		t.Fatal("the read was not cached for the next viewer")
	}
}

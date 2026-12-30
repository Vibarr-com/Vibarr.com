package vpn_test

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/vpn"
)

func TestGuardCheckTorrentCoalescesAndDoesNotBlockInvalidate(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	g := vpn.NewGuard(dbm, nil, nil)
	ctx := context.Background()
	en := true
	url := "http://127.0.0.1:18000"
	pf := true
	if _, err := g.UpdateConfig(ctx, vpn.ConfigPatch{
		KillSwitchEnabled: &en,
		GluetunControlURL: &url,
		PortForwarding:    &pf,
	}); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var probeCalls atomic.Int32
	g.SetProbe(func(ctx context.Context, u string, auth vpn.ControlAuth) (vpn.GluetunStatus, error) {
		probeCalls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return vpn.GluetunStatus{
			ControlURL:    u,
			Connected:     true,
			VPNStatus:     "running",
			PublicIP:      "198.51.100.22",
			ForwardedPort: 45123,
			Detail:        "ok",
		}, nil
	})

	var syncedPorts atomic.Int32
	portDone := make(chan int, 4)
	g.SetOnForwardedPort(func(ctx context.Context, port int) {
		syncedPorts.Add(1)
		portDone <- port
	})

	// Launch 4 concurrent CheckTorrent calls -> must coalesce to 1 live Gluetun probe.
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = g.CheckTorrent(ctx, "test", "Movie.2026")
		}(i)
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("probe never started")
	}

	// While the live probe is blocked in network I/O, Invalidate() MUST return immediately (g.mu not held across probe!).
	invDone := make(chan struct{})
	go func() {
		g.Invalidate()
		close(invDone)
	}()
	select {
	case <-invDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Invalidate() blocked on in-flight Gluetun network probe")
	}

	close(release)
	wg.Wait()

	for i, e := range errs {
		if e != nil {
			t.Fatalf("CheckTorrent[%d] failed: %v", i, e)
		}
	}
	if got := probeCalls.Load(); got != 1 {
		t.Fatalf("expected 4 concurrent CheckTorrent calls to coalesce to 1 Gluetun probe, got %d", got)
	}
	select {
	case p := <-portDone:
		if p != 45123 {
			t.Fatalf("expected forwarded port 45123, got %d", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected forwarded port callback")
	}

	// Updating PortForwarding/StaticForwardedPort config must reset lastFwdPort so the next probe re-syncs.
	pfOn := true
	if _, err := g.UpdateConfig(ctx, vpn.ConfigPatch{PortForwarding: &pfOn}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	if err := g.CheckTorrent(ctx, "test", "Movie.2026.2"); err != nil {
		t.Fatalf("second CheckTorrent failed: %v", err)
	}
	select {
	case p := <-portDone:
		if p != 45123 {
			t.Fatalf("expected re-synced port 45123 after UpdateConfig, got %d", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected forwarded port re-sync after UpdateConfig")
	}
}

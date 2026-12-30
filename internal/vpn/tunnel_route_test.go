package vpn_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/vpn"
)

const tunnelIP = "185.159.157.42"

type fakeTunnel struct {
	mu      sync.Mutex
	now     time.Time
	up      atomic.Bool
	ownIP   atomic.Value // string
	lookups atomic.Int32
	lookErr atomic.Bool
}

func (f *fakeTunnel) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeTunnel) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

// newRouteGuard returns a guard with the kill switch on and every network check faked.
func newRouteGuard(t *testing.T, controlURL string, sharedNetwork bool) (*vpn.Guard, *fakeTunnel) {
	t.Helper()
	g, _, _ := openTestGuard(t)
	t.Cleanup(g.DrainCallbacks)
	f := &fakeTunnel{now: time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)}
	f.up.Store(true)
	f.ownIP.Store(tunnelIP)
	g.SetClock(f.clock)
	g.SetProbe(func(_ context.Context, url string, _ vpn.ControlAuth) (vpn.GluetunStatus, error) {
		return vpn.GluetunStatus{ControlURL: url, Connected: f.up.Load(), PublicIP: tunnelIP}, nil
	})
	g.SetEgressProbe(func(context.Context) (string, error) {
		f.lookups.Add(1)
		if f.lookErr.Load() {
			return "", errors.New("lookup failed")
		}
		return f.ownIP.Load().(string), nil
	})
	g.SetLocalTunnelCheck(func() bool { return sharedNetwork })
	g.SetIPv6BypassCheck(func(context.Context) bool { return false })
	if _, err := g.UpdateConfig(context.Background(), vpn.ConfigPatch{
		KillSwitchEnabled: boolPtr(true),
		GluetunControlURL: strPtr(controlURL),
	}); err != nil {
		t.Fatal(err)
	}
	return g, f
}

func wantTunnel(t *testing.T, g *vpn.Guard, want bool, reasonHas string) {
	t.Helper()
	ok, reason := g.TunnelUp(context.Background())
	if ok != want {
		t.Fatalf("TunnelUp = %v (%q), want %v", ok, reason, want)
	}
	if reasonHas != "" && !strings.Contains(reason, reasonHas) {
		t.Fatalf("reason %q does not mention %q", reason, reasonHas)
	}
}

func TestTunnelUpRejectsStaleSavedStatus(t *testing.T) {
	ctx := context.Background()
	g, f := newRouteGuard(t, "http://gluetun:8000", false)
	f.advance(-72 * time.Hour)
	g.RecordProbeResult(ctx, "connected", tunnelIP, true)
	f.advance(72 * time.Hour)

	// Nothing checked in this process yet: only the saved status, three days old, is known.
	wantTunnel(t, g, false, "out of date")
}

func TestTunnelUpRejectsStatusOlderThanTwoCheckIntervals(t *testing.T) {
	ctx := context.Background()
	g, f := newRouteGuard(t, "http://gluetun:8000", false)
	wantTunnel(t, g, false, "")
	g.Recheck(ctx)
	wantTunnel(t, g, true, "")
	f.advance(3 * time.Minute)
	wantTunnel(t, g, false, "out of date")
}

func TestTunnelUpFailsClosedWhenOwnTrafficBypassesVPN(t *testing.T) {
	ctx := context.Background()
	g, f := newRouteGuard(t, "http://gluetun:8000", false)
	f.ownIP.Store("203.0.113.77")
	wantTunnel(t, g, false, "")
	g.Recheck(ctx)
	wantTunnel(t, g, false, `network_mode: "service:gluetun"`)
	if _, reason := g.TunnelUp(ctx); strings.Contains(reason, "203.0.113.77") {
		t.Fatalf("the real address must never appear in the reason: %q", reason)
	}

	f.lookErr.Store(true)
	f.advance(10 * time.Second)
	g.Recheck(ctx)
	wantTunnel(t, g, false, "could not be looked up")

	f.lookErr.Store(false)
	f.ownIP.Store(tunnelIP)
	f.advance(10 * time.Second)
	g.Recheck(ctx)
	wantTunnel(t, g, true, "")
}

func TestTunnelUpTrustsSharedNetworkWithoutLookup(t *testing.T) {
	ctx := context.Background()
	g, f := newRouteGuard(t, "http://127.0.0.1:8000", true)
	wantTunnel(t, g, false, "")
	g.Recheck(ctx)
	wantTunnel(t, g, true, "")
	if n := f.lookups.Load(); n != 0 {
		t.Fatalf("shared network needs no address lookup, made %d", n)
	}
}

func TestTunnelUpLoopbackWithoutTunnelDeviceStillChecksAddress(t *testing.T) {
	ctx := context.Background()
	// Gluetun published on this computer's loopback while Vibarr runs outside its network.
	g, f := newRouteGuard(t, "http://127.0.0.1:8000", false)
	f.ownIP.Store("203.0.113.77")
	wantTunnel(t, g, false, "")
	g.Recheck(ctx)
	wantTunnel(t, g, false, "does not go through the VPN")
	if f.lookups.Load() == 0 {
		t.Fatal("own address was never checked")
	}
}

func TestTunnelUpRecoversOnItsOwnAfterVPNBlip(t *testing.T) {
	ctx := context.Background()
	g, f := newRouteGuard(t, "http://gluetun:8000", false)
	var lost atomic.Int32
	g.SetOnTunnelLost(func(context.Context) { lost.Add(1) })
	wantTunnel(t, g, false, "")
	g.Recheck(ctx)
	wantTunnel(t, g, true, "")

	f.up.Store(false)
	f.advance(15 * time.Second)
	g.Recheck(ctx)
	wantTunnel(t, g, false, "disconnected")
	if lost.Load() != 1 {
		t.Fatalf("tunnel-lost hook ran %d times, want 1", lost.Load())
	}

	f.up.Store(true)
	f.advance(15 * time.Second)
	g.Recheck(ctx)
	wantTunnel(t, g, true, "")
}

func TestWatchChecksAtStartup(t *testing.T) {
	g, _ := newRouteGuard(t, "http://gluetun:8000", true)
	var probes atomic.Int32
	g.SetProbe(func(_ context.Context, url string, _ vpn.ControlAuth) (vpn.GluetunStatus, error) {
		probes.Add(1)
		return vpn.GluetunStatus{ControlURL: url, Connected: true, PublicIP: tunnelIP}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.Watch(ctx, time.Hour)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for probes.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if probes.Load() == 0 {
		t.Fatal("Watch did not check the tunnel when it started")
	}
}

package vpn_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/vpn"
)

func TestRecheckRecordsStatusAndReportsLostTunnel(t *testing.T) {
	ctx := context.Background()
	g, _, _ := openTestGuard(t)

	var probes, lost atomic.Int32
	var up atomic.Bool
	up.Store(true)
	g.SetProbe(func(ctx context.Context, url string, _ vpn.ControlAuth) (vpn.GluetunStatus, error) {
		probes.Add(1)
		return vpn.GluetunStatus{ControlURL: url, Connected: up.Load(), PublicIP: "185.159.157.42"}, nil
	})
	g.SetOnTunnelLost(func(context.Context) { lost.Add(1) })

	if got := g.Recheck(ctx); got != "" || probes.Load() != 0 {
		t.Fatalf("kill switch off: got %q with %d probes, want no probe", got, probes.Load())
	}

	if _, err := g.UpdateConfig(ctx, vpn.ConfigPatch{
		KillSwitchEnabled: boolPtr(true),
		GluetunControlURL: strPtr("http://gluetun:8000"),
	}); err != nil {
		t.Fatal(err)
	}

	if got := g.Recheck(ctx); got != "connected" {
		t.Fatalf("got %q, want connected", got)
	}
	if lost.Load() != 0 {
		t.Fatal("tunnel-lost callback ran while connected")
	}

	up.Store(false)
	if got := g.Recheck(ctx); got != "disconnected" {
		t.Fatalf("got %q, want disconnected", got)
	}
	if lost.Load() != 1 {
		t.Fatalf("tunnel-lost callback ran %d times, want 1", lost.Load())
	}
	if st := g.GetConfig(ctx).LastStatus; st != "disconnected" {
		t.Fatalf("recorded status %q, want disconnected", st)
	}
	if g.PublicHealthSummary(ctx)["healthy"].(bool) {
		t.Fatal("health summary still healthy after the tunnel dropped")
	}

	g.Recheck(ctx)
	if lost.Load() != 1 {
		t.Fatalf("tunnel-lost callback repeated while still down: %d", lost.Load())
	}
}

func TestRecheckStillFiresTunnelLostWhenGrabNoticedOutageFirst(t *testing.T) {
	ctx := context.Background()
	g, _, _ := openTestGuard(t)

	var lost atomic.Int32
	var up atomic.Bool
	up.Store(true)
	g.SetProbe(func(ctx context.Context, url string, _ vpn.ControlAuth) (vpn.GluetunStatus, error) {
		return vpn.GluetunStatus{ControlURL: url, Connected: up.Load(), PublicIP: "185.159.157.42"}, nil
	})
	g.SetOnTunnelLost(func(context.Context) { lost.Add(1) })

	if _, err := g.UpdateConfig(ctx, vpn.ConfigPatch{
		KillSwitchEnabled: boolPtr(true),
		GluetunControlURL: strPtr("http://gluetun:8000"),
	}); err != nil {
		t.Fatal(err)
	}
	if got := g.Recheck(ctx); got != "connected" {
		t.Fatalf("initial recheck: got %q, want connected", got)
	}

	// Simulate an outage noticed by CheckTorrent (writing "disconnected" to DB) before Recheck runs.
	up.Store(false)
	g.Invalidate()
	if err := g.CheckTorrent(ctx, "test", "Example.Release"); err == nil {
		t.Fatal("expected CheckTorrent to block while tunnel is down")
	}
	if st := g.GetConfig(ctx).LastStatus; st != "disconnected" {
		t.Fatalf("expected CheckTorrent to persist disconnected status, got %q", st)
	}

	if got := g.Recheck(ctx); got != "disconnected" {
		t.Fatalf("recheck after outage: got %q, want disconnected", got)
	}
	if lost.Load() != 1 {
		t.Fatalf("tunnel-lost callback ran %d times, want 1 even when CheckTorrent persisted outage first", lost.Load())
	}
}

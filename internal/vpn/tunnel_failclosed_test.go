package vpn_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestTunnelUpFailsClosedWhenTunnelDeviceDisappears(t *testing.T) {
	ctx := context.Background()
	g, f := newRouteGuard(t, "http://127.0.0.1:8000", true)
	var shared atomic.Bool
	shared.Store(true)
	g.SetLocalTunnelCheck(shared.Load)
	wantTunnel(t, g, false, "")
	g.DrainCallbacks()
	g.ResumeCallbacks()
	g.Recheck(ctx)
	wantTunnel(t, g, true, "")

	// The tunnel device is gone and Vibarr's traffic now leaves from the home address,
	// while Gluetun still answers "running".
	shared.Store(false)
	f.ownIP.Store("203.0.113.77")
	f.advance(15 * time.Second)
	g.Recheck(ctx)
	wantTunnel(t, g, false, "does not go through the VPN")
}

func TestTunnelUpRejectsRouteCheckThatWasNeverRepeated(t *testing.T) {
	ctx := context.Background()
	g, f := newRouteGuard(t, "http://gluetun:8000", false)
	wantTunnel(t, g, false, "")
	g.DrainCallbacks()
	g.Recheck(ctx)
	wantTunnel(t, g, true, "")

	// Only manual tests keep the tunnel status fresh; the route itself is not looked at again.
	for i := 0; i < 20; i++ {
		f.advance(time.Minute)
		if _, err := g.ProbeAndRecord(ctx, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	wantTunnel(t, g, false, "still checking")
}

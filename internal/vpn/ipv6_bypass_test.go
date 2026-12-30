package vpn_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestTunnelUpFailsClosedWhenIPv6LeavesOutsideVPN(t *testing.T) {
	ctx := context.Background()
	g, f := newRouteGuard(t, "http://gluetun:8000", false)
	var leaks atomic.Bool
	leaks.Store(true)
	g.SetIPv6BypassCheck(func(context.Context) bool { return leaks.Load() })
	wantTunnel(t, g, false, "")
	g.DrainCallbacks()
	g.ResumeCallbacks()

	g.Recheck(ctx)
	wantTunnel(t, g, false, "IPv6")

	leaks.Store(false)
	f.advance(15 * time.Second)
	g.Recheck(ctx)
	wantTunnel(t, g, true, "")
}

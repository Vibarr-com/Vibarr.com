package vpn_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/vpn"
)

func portGuard(t *testing.T, provider string, static int) (*vpn.Guard, *atomic.Int32, func(want ...int)) {
	t.Helper()
	g, _, _ := openTestGuard(t)
	t.Cleanup(g.DrainCallbacks)
	var port atomic.Int32
	g.SetProbe(func(_ context.Context, url string, _ vpn.ControlAuth) (vpn.GluetunStatus, error) {
		return vpn.GluetunStatus{ControlURL: url, Connected: true, PublicIP: "185.159.157.42", ForwardedPort: int(port.Load())}, nil
	})
	got := make(chan int, 16)
	g.SetOnForwardedPort(func(_ context.Context, p int) { got <- p })
	if _, err := g.UpdateConfig(context.Background(), vpn.ConfigPatch{
		KillSwitchEnabled:   boolPtr(true),
		GluetunControlURL:   strPtr("http://gluetun:8000"),
		Provider:            strPtr(provider),
		PortForwarding:      boolPtr(true),
		StaticForwardedPort: &static,
	}); err != nil {
		t.Fatal(err)
	}
	// recheck runs one background check and compares the ports handed on by it.
	recheck := func(want ...int) {
		t.Helper()
		if st := g.Recheck(context.Background()); st != "connected" {
			t.Fatalf("status %q, want connected", st)
		}
		g.DrainCallbacks()
		g.ResumeCallbacks()
		var seen []int
		for len(got) > 0 {
			seen = append(seen, <-got)
		}
		if len(seen) != len(want) || (len(want) > 0 && seen[0] != want[0]) {
			t.Fatalf("synced ports %v, want %v", seen, want)
		}
	}
	return g, &port, recheck
}

func TestRecheckSyncsNewForwardedPort(t *testing.T) {
	_, port, recheck := portGuard(t, "protonvpn", 51413)
	port.Store(45001)
	recheck(45001)
	recheck()
	port.Store(45002)
	recheck(45002)
	// Right after a reconnect Gluetun has no port yet; a leftover static port must not be used.
	port.Store(0)
	recheck()
	port.Store(45003)
	recheck(45003)
}

func TestRecheckSyncsStaticForwardedPort(t *testing.T) {
	g, _, recheck := portGuard(t, "airvpn", 40100)
	recheck(40100)
	next := 40200
	if _, err := g.UpdateConfig(context.Background(), vpn.ConfigPatch{StaticForwardedPort: &next}); err != nil {
		t.Fatal(err)
	}
	recheck(40200)
}

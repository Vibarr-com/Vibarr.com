package vpn_test

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/vpn"
)

func TestTunnelUpFailsClosedAfterControlURLChange(t *testing.T) {
	ctx := context.Background()
	g, _ := newRouteGuard(t, "http://gluetun:8000", false)
	wantTunnel(t, g, false, "")
	g.DrainCallbacks()
	g.ResumeCallbacks()
	g.Recheck(ctx)
	wantTunnel(t, g, true, "")

	if _, err := g.UpdateConfig(ctx, vpn.ConfigPatch{GluetunControlURL: strPtr("http://other-gluetun:8000")}); err != nil {
		t.Fatal(err)
	}
	// The new address has never been checked: the old address's result must not count.
	if ok, reason := g.TunnelUp(ctx); ok {
		t.Fatalf("TunnelUp = true (%q) for a control URL that was never checked", reason)
	}
	if cfg := g.GetConfig(ctx); cfg.LastStatus == "connected" || cfg.LastPublicIP != "" {
		t.Fatalf("saved status still describes the old address: %q %q", cfg.LastStatus, cfg.LastPublicIP)
	}
	g.DrainCallbacks()
}

package vpn_test

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/vpn"
)

func TestBlockedTorrentReasonDoesNotNameTheControlAddress(t *testing.T) {
	ctx := context.Background()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	g, _, bus := openTestGuard(t)
	t.Cleanup(g.DrainCallbacks)
	if _, err := g.UpdateConfig(ctx, vpn.ConfigPatch{
		KillSwitchEnabled: boolPtr(true),
		GluetunControlURL: strPtr("http://" + addr),
	}); err != nil {
		t.Fatal(err)
	}
	err = g.CheckTorrent(ctx, "api", "Some.Release")
	var ge *downloads.GateError
	if !errors.As(err, &ge) || ge.Status != "unreachable" {
		t.Fatalf("CheckTorrent = %v, want GateError{Status:unreachable}", err)
	}
	_, port, _ := net.SplitHostPort(addr)
	for _, leak := range []string{addr, "127.0.0.1", port, "dial tcp", "/v1/"} {
		if strings.Contains(ge.Reason, leak) {
			t.Fatalf("reason %q contains %q", ge.Reason, leak)
		}
	}
	if !strings.Contains(ge.Reason, "Gluetun") {
		t.Fatalf("reason %q does not say what could not be reached", ge.Reason)
	}
	evs, _ := bus.ListRecent(ctx, 0, 20)
	for _, ev := range evs {
		if reason, _ := ev.Data["reason"].(string); strings.Contains(reason, addr) {
			t.Fatalf("event %s carries the control address: %q", ev.Type, reason)
		}
	}
}

func TestTunnelUpReasonIsPlainWords(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		probe func(url string) (vpn.GluetunStatus, error)
		want  string
	}{
		{"sign-in refused", func(string) (vpn.GluetunStatus, error) { return vpn.GluetunStatus{}, vpn.ErrAuthFailed }, "sign-in"},
		{"redirect", func(string) (vpn.GluetunStatus, error) { return vpn.GluetunStatus{}, vpn.ErrRedirect }, "redirect"},
		{"not reachable", func(string) (vpn.GluetunStatus, error) { return vpn.GluetunStatus{}, errors.New("dial failed") }, "could not reach Gluetun"},
		{"no status route", func(u string) (vpn.GluetunStatus, error) {
			return vpn.GluetunStatus{ControlURL: u, Connected: true, StatusRouteMissing: true, PublicIP: tunnelIP}, nil
		}, "did not report"},
		{"down", func(u string) (vpn.GluetunStatus, error) { return vpn.GluetunStatus{ControlURL: u}, nil }, "disconnected"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, _ := newRouteGuard(t, "http://gluetun:8000", false)
			g.SetProbe(func(_ context.Context, u string, _ vpn.ControlAuth) (vpn.GluetunStatus, error) { return tc.probe(u) })
			g.Recheck(ctx)
			ok, reason := g.TunnelUp(ctx)
			if ok {
				t.Fatal("TunnelUp = true")
			}
			for _, raw := range []string{"auth_failed", "redirect_blocked", "unreachable", "is unknown"} {
				if strings.Contains(reason, raw) {
					t.Fatalf("reason %q shows the internal status %q", reason, raw)
				}
			}
			if !strings.Contains(reason, tc.want) {
				t.Fatalf("reason %q does not mention %q", reason, tc.want)
			}
		})
	}
}

func TestTunnelUpSaysWhenGluetunReportsNoAddress(t *testing.T) {
	ctx := context.Background()
	g, f := newRouteGuard(t, "http://gluetun:8000", false)
	g.SetProbe(func(_ context.Context, u string, _ vpn.ControlAuth) (vpn.GluetunStatus, error) {
		return vpn.GluetunStatus{ControlURL: u, Connected: true, VPNStatus: "running"}, nil
	})
	wantTunnel(t, g, false, "")
	g.DrainCallbacks()
	g.Recheck(ctx)
	wantTunnel(t, g, false, "Gluetun did not report its public address")
	if n := f.lookups.Load(); n != 0 {
		t.Fatalf("made %d address lookups with nothing to compare against", n)
	}
}

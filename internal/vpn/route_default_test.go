package vpn

import (
	"net/netip"
	"testing"
)

func TestHasDefaultTunnelRouteRejectsUnrelatedTunnelInterface(t *testing.T) {
	// Host running an unrelated WireGuard interface (e.g. remote-access wg0) while default
	// internet traffic leaves via the LAN NIC must NOT bypass the public-IP comparison.
	ifaces := []tunnelIface{
		{name: "br0", up: true, addrs: []netip.Addr{netip.MustParseAddr("192.168.100.10")}},
		{name: "wg0", up: true, addrs: []netip.Addr{netip.MustParseAddr("10.253.0.1")}},
		{name: "tunl0", up: true, addrs: []netip.Addr{netip.MustParseAddr("192.168.100.10")}},
	}
	if hasDefaultTunnelRoute(netip.MustParseAddr("192.168.100.10"), ifaces) {
		t.Fatal("unrelated wg0 / tunl0 must not be treated as carrying the default internet route")
	}

	// When the container shares Gluetun's network namespace, the default route source IP is on tun0/wg0.
	if !hasDefaultTunnelRoute(netip.MustParseAddr("10.253.0.1"), ifaces) {
		t.Fatal("expected up wg0 matching default route source IP to be recognized as shared tunnel")
	}

	// A down tunnel interface must never match even if its address is present.
	downIfaces := []tunnelIface{
		{name: "tun0", up: false, addrs: []netip.Addr{netip.MustParseAddr("10.8.0.2")}},
	}
	if hasDefaultTunnelRoute(netip.MustParseAddr("10.8.0.2"), downIfaces) {
		t.Fatal("down tun0 must not satisfy default tunnel route check")
	}
}

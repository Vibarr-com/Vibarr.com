package vpn

import (
	"net/netip"
	"testing"
)

func TestDefaultRoutesUseTunnelChecksDualStackIPv6(t *testing.T) {
	wgV4 := netip.MustParseAddr("10.64.0.2")
	wgV6 := netip.MustParseAddr("fc00:bbbb::2")
	ethV4 := netip.MustParseAddr("192.168.1.50")
	ethV6 := netip.MustParseAddr("2001:db8::50")

	ifaces := []tunnelIface{
		{name: "wg0", up: true, addrs: []netip.Addr{wgV4, wgV6}},
		{name: "eth0", up: true, addrs: []netip.Addr{ethV4, ethV6}},
	}

	cases := []struct {
		name  string
		v4    netip.Addr
		v6    netip.Addr
		hasV6 bool
		want  bool
	}{
		{"ipv4_only_via_wg", wgV4, netip.Addr{}, false, true},
		{"dual_stack_both_via_wg", wgV4, wgV6, true, true},
		{"ipv4_via_wg_ipv6_leaks_eth0", wgV4, ethV6, true, false},
		{"ipv4_on_eth0_no_ipv6", ethV4, netip.Addr{}, false, false},
		{"ipv4_via_wg_invalid_ipv6_ignored", wgV4, netip.Addr{}, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := defaultRoutesUseTunnel(tc.v4, tc.v6, tc.hasV6, ifaces); got != tc.want {
				t.Fatalf("defaultRoutesUseTunnel = %v, want %v", got, tc.want)
			}
		})
	}
}

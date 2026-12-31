package torrent

import (
	"net/netip"
	"testing"
)

func TestTrackerAndPeerAlwaysBlockScopedIPv6AndMetadata(t *testing.T) {
	blocked := []string{
		"fe80::1%eth0",
		"fd00:ec2::254%eth0",
		"64:ff9b::169.254.169.254%en0",
		"2002:a9fe:a9fe::1%en0",
		"2606:4700:4700::1111%en0",
		"169.254.169.254",
		"169.254.170.2",
		"100.100.100.200",
		"168.63.129.16",
		"fd00:ec2::254",
		"fe80::1",
		"64:ff9b::1.2.3.4",
		"64:ff9b::169.254.169.254",
		"64:ff9b:1::1",
		"2002:c000:0201::1",
	}
	for _, raw := range blocked {
		addr := netip.MustParseAddr(raw)
		for _, allowLocal := range []bool{false, true} {
			if TrackerAddrAllowed(addr, allowLocal) {
				t.Errorf("TrackerAddrAllowed(%q, allowLocal=%v) = true, want false", raw, allowLocal)
			}
			ap := netip.AddrPortFrom(addr, 6881)
			if PeerAddrAllowed(ap, allowLocal) {
				t.Errorf("PeerAddrAllowed(%q, allowLocal=%v) = true, want false", raw, allowLocal)
			}
		}
	}
}

package torrent

import (
	"net/netip"
	"testing"
)

func TestPeerAddrAllowedBlocksPrivateAndSpecialRangesByDefault(t *testing.T) {
	blocked := []string{
		"127.0.0.1:6881",
		"[::1]:6881",
		"10.0.0.5:6881",
		"172.16.0.5:6881",
		"192.168.1.50:6881",
		"100.64.0.10:6881",
		"169.254.169.254:80",
		"[fc00::1]:6881",
		"[fd12:3456::1]:6881",
		"[fe80::1]:6881",
		"[64:ff9b::192.0.2.1]:6881",
		"[2002:0a00:0001::1]:6881",
		"0.0.0.0:6881",
		"198.51.100.10:0",
	}
	for _, raw := range blocked {
		ap := netip.MustParseAddrPort(raw)
		if PeerAddrAllowed(ap, false) {
			t.Errorf("PeerAddrAllowed(%s, false) = true, want false", raw)
		}
	}

	allowed := []string{
		"198.51.100.10:51413",
		"203.0.113.42:6881",
		"[2001:db8::42]:51413",
	}
	for _, raw := range allowed {
		ap := netip.MustParseAddrPort(raw)
		if !PeerAddrAllowed(ap, false) {
			t.Errorf("PeerAddrAllowed(%s, false) = false, want true", raw)
		}
	}

	if !PeerAddrAllowed(netip.MustParseAddrPort("127.0.0.1:51413"), true) {
		t.Error("PeerAddrAllowed(127.0.0.1:51413, true) = false, want true for test mode")
	}
}

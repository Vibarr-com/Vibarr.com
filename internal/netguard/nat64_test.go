package netguard

import (
	"net/netip"
	"testing"
)

func TestLocalUseNAT64OnlyUnwrapsLastFourBytes(t *testing.T) {
	// A translator using a /48, /56 or /64 slice of the local-use block keeps the
	// IPv4 target in the middle of the address, not in the last four bytes.
	hidden := []string{
		"64:ff9b:1:a9fe:a9:fe00:808:808",
		"64:ff9b:1:7f00:0:100:808:808",
		"64:ff9b:1:a9:fea9:fe00:808:808",
		"64:ff9b:1:0:a9:fea9:fe08:808",
		"64:ff9b:1:c0a8:1:100:101:101",
	}
	for _, raw := range hidden {
		addr := netip.MustParseAddr(raw)
		if err := CheckPublicIP(addr); err == nil {
			t.Errorf("CheckPublicIP(%q) succeeded, want blocked", raw)
		}
		if err := CheckPeerIP(addr, true, false, true); err == nil {
			t.Errorf("CheckPeerIP(%q, allowPrivate, allowLoopback) succeeded, want blocked", raw)
		}
	}
	if err := CheckPublicIP(netip.MustParseAddr("64:ff9b:1::8.8.8.8")); err != nil {
		t.Errorf("local-use NAT64 address for a public host rejected: %v", err)
	}
	if err := CheckPublicIP(netip.MustParseAddr("64:ff9b:1::10.0.0.1")); err == nil {
		t.Error("local-use NAT64 address for a private host accepted as public")
	}
}

package iptv

import (
	"net/netip"
	"testing"
)

func TestIsPrivateAddrUnwrapsEmbeddedIPv4(t *testing.T) {
	for _, s := range []string{"64:ff9b::7f00:1", "64:ff9b::a00:a", "64:ff9b::c0a8:101", "64:ff9b:1::c0a8:101", "2002:c0a8:101::1", "2002:7f00:1::", "::", "0.0.0.0"} {
		if !isPrivateAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s should count as a local address", s)
		}
	}
	for _, s := range []string{"64:ff9b::808:808", "2002:808:808::1", "2001:4860:4860::8888", "8.8.8.8"} {
		if isPrivateAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s is public", s)
		}
	}
}

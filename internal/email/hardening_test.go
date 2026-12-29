package email

import (
	"net/netip"
	"testing"
)

func TestEmailLoopbackHostAndReservedCIDRPolicy(t *testing.T) {
	if !isLoopbackHost("localhost") || !isLoopbackHost("localhost.") || !isLoopbackHost("relay.localhost") || !isLoopbackHost("127.0.0.1") || !isLoopbackHost("::1") {
		t.Fatalf("expected loopback hostnames and IPs to be recognized")
	}
	if isLoopbackHost("smtp.example.com") || isLoopbackHost("192.168.1.5") {
		t.Fatalf("non-loopback host misclassified as loopback")
	}

	// Non-loopback host in plain mode must NOT allow dialing 127.0.0.1 via DNS rebinding.
	allowLoopback := TLSModePlain == TLSModePlain && isLoopbackHost("smtp.example.com")
	if err := checkSMTPAddr(netip.MustParseAddr("127.0.0.1"), allowLoopback); err == nil {
		t.Fatalf("expected 127.0.0.1 to be blocked when configured host is non-loopback")
	}
	if err := checkSMTPAddr(netip.MustParseAddr("127.0.0.1"), true); err != nil {
		t.Fatalf("expected 127.0.0.1 to be allowed when host is loopback in plain mode: %v", err)
	}

	blocked := []string{
		"64:ff9b:1::169.254.169.254",
		"240.0.0.1",
		"198.18.0.1",
		"192.0.0.1",
		"2002::1",
	}
	for _, ip := range blocked {
		if err := checkSMTPAddr(netip.MustParseAddr(ip), true); err == nil {
			t.Errorf("checkSMTPAddr(%q, true) succeeded, want error", ip)
		}
	}
}

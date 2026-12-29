package netguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestScopedIPv6AddressesAreBlocked(t *testing.T) {
	scoped := []string{
		"fd12:3456:789a::1%en0",
		"fd00:ec2::254%eth0",
		"64:ff9b::127.0.0.1%en0",
		"64:ff9b::169.254.169.254%en0",
		"2002:7f00:1::1%en0",
		"2001::1%en0",
		"fec0::1%en0",
		"::7f00:1%en0",
		"2606:4700:4700::1111%en0",
	}
	for _, raw := range scoped {
		addr := netip.MustParseAddr(raw)
		if err := CheckPublicIP(addr); err == nil {
			t.Errorf("CheckPublicIP(%q) succeeded, want blocked", raw)
		}
		if err := CheckPeerIP(addr, true, false, true); err == nil {
			t.Errorf("CheckPeerIP(%q, allowPrivate, allowLoopback) succeeded, want blocked", raw)
		}
	}
	for _, raw := range []string{
		"https://[fd12:3456:789a::1%25en0]/feed.xml",
		"https://[fd00:ec2::254%25eth0]/latest/meta-data/",
	} {
		if _, err := ValidatePublicHTTPSURL(raw, 1024); err == nil {
			t.Errorf("ValidatePublicHTTPSURL(%q) succeeded, want error", raw)
		}
	}
}

func TestScopedIPv6LiteralIsRefusedBeforeDial(t *testing.T) {
	client := NewHTTPClient(ClientConfig{
		Timeout: 2 * time.Second,
		LookupIPAddr: func(ctx context.Context, host string) ([]net.IPAddr, error) {
			return nil, errors.New("lookup must not run for an IP literal")
		},
	})
	resp, err := client.Get("https://[fd00:ec2::254%25lo0]/latest/meta-data/")
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("request to a scoped private IPv6 literal succeeded, want ErrUnsafeURL")
	}
	if !errors.Is(err, ErrUnsafeURL) {
		t.Fatalf("got %v, want ErrUnsafeURL", err)
	}
}

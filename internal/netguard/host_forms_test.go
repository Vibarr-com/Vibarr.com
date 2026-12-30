package netguard

import "testing"

func TestNumericHostFormsAreNotTreatedAsNames(t *testing.T) {
	bad := []string{
		"https://2130706433/poster.jpg",
		"https://017700000001/poster.jpg",
		"https://0x7f000001/poster.jpg",
		"https://0x7f.0.0.1/poster.jpg",
		"https://0X7F.1/poster.jpg",
		"https://0177.0.0.1/poster.jpg",
		"https://127.1/poster.jpg",
		"https://127.0.1/poster.jpg",
		"https://10.0.0.1./poster.jpg",
		"https://127.0.0.1./poster.jpg",
		"https://192.168.1.1.:8443/poster.jpg",
		"https://169.254.169.254./latest/meta-data/",
		"https://0xa9.0xfe.0xa9.0xfe/latest/meta-data/",
		"https://example.com.0x7f000001/poster.jpg",
		"https://1.2.3.4.5/poster.jpg",
	}
	for _, raw := range bad {
		if _, err := ValidatePublicHTTPSURL(raw, 1024); err == nil {
			t.Errorf("ValidatePublicHTTPSURL(%q) succeeded, want error", raw)
		}
	}
	for _, host := range []string{"2130706433", "0x7f.0.0.1", "0177.0.0.1", "127.1", "10.0.0.1.", "0xa9.0xfe.0xa9.0xfe"} {
		if !IsBlockedHostname(host, true, true) {
			t.Errorf("IsBlockedHostname(%q) = false with private and loopback allowed, want blocked", host)
		}
	}
	for _, host := range []string{"192.168.1.50", "10.0.0.1", "8.8.8.8", "fd12::1", "nas.example.com", "1e100.net", "host-0x7f.example.com", "123.example.com", "0xdeadbeef.example.com", "example.x0"} {
		if IsBlockedHostname(host, true, true) {
			t.Errorf("IsBlockedHostname(%q) = true, want allowed", host)
		}
	}
	good := []string{
		"https://1e100.net/poster.jpg",
		"https://8.8.8.8/poster.jpg",
		"https://123.example.com/poster.jpg",
	}
	for _, raw := range good {
		if _, err := ValidatePublicHTTPSURL(raw, 1024); err != nil {
			t.Errorf("ValidatePublicHTTPSURL(%q) failed: %v", raw, err)
		}
	}
}

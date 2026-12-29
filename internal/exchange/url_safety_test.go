package exchange

import (
	"errors"
	"testing"
)

func TestPeerAndPosterURLsRejectDisguisedAddresses(t *testing.T) {
	disguised := []string{
		"https://0x7f.0.0.1",
		"https://127.1",
		"https://0177.0.0.1:8443",
		"https://2130706433",
		"https://127.0.0.1.",
		"https://169.254.169.254.",
		"https://[fd00:ec2::254%25eth0]",
		"https://[fd12:3456:789a::1%25en0]",
	}
	for _, raw := range disguised {
		for _, allowPrivate := range []bool{false, true} {
			if _, err := ValidatePeerURL(raw, allowPrivate); !errors.Is(err, ErrUnsafePeerURL) {
				t.Errorf("ValidatePeerURL(%q, %v) = %v, want ErrUnsafePeerURL", raw, allowPrivate, err)
			}
		}
		if got := sanitizeRemotePosterURL(raw + "/poster.jpg"); got != "" {
			t.Errorf("sanitizeRemotePosterURL(%q) = %q, want empty", raw, got)
		}
	}
	if _, err := ValidatePeerURL("http://192.168.1.50:9700", true); err != nil {
		t.Errorf("private LAN peer rejected: %v", err)
	}
	if got := sanitizeRemotePosterURL("https://image.example.com/p/1.jpg"); got == "" {
		t.Error("public poster URL rejected")
	}
}

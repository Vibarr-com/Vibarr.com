package downloads

import (
	"errors"
	"testing"
)

func TestCheckReleaseDialAddressBlocksScopedIPv6AndMetadata(t *testing.T) {
	blocked := []string{
		"[fe80::1%eth0]:80",
		"[fd00:ec2::254%eth0]:80",
		"[64:ff9b::169.254.169.254%en0]:80",
		"[2002:a9fe:a9fe::1%en0]:80",
		"[2606:4700:4700::1111%en0]:443",
		"169.254.169.254:80",
		"169.254.170.2:80",
		"100.100.100.200:80",
		"168.63.129.16:80",
		"[fd00:ec2::254]:80",
		"[64:ff9b::169.254.169.254]:80",
		"[64:ff9b::100.100.100.200]:80",
		"[64:ff9b::168.63.129.16]:80",
		"[64:ff9b:1::1]:80",
		"[2002:a9fe:a9fe::1]:80",
		"[2002:6464:64c8::1]:80",
		"[2002:a83f:8110::1]:80",
	}
	for _, addr := range blocked {
		if err := checkReleaseDialAddress(addr); !errors.Is(err, errPolicyRejected) {
			t.Errorf("checkReleaseDialAddress(%q) = %v, want errPolicyRejected", addr, err)
		}
	}
}

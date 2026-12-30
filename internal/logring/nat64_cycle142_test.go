package logring

import (
	"strings"
	"testing"
)

func TestSinkDialAddressBlocksNAT64AndBracketedMetadataAllowsLAN(t *testing.T) {
	for _, bad := range []string{
		"169.254.169.254:80",
		"168.63.129.16:80",
		"100.100.100.200:80",
		"[fd00:ec2::254]",
		"[fd00:ec2::254]:80",
		"[64:ff9b::169.254.169.254]:3100",
		"[64:ff9b::168.63.129.16]:3100",
		"[64:ff9b::100.100.100.200]:3100",
		"[64:ff9b::0.0.0.0]:514",
		"[64:ff9b:1::1]:3100",
		"[2002:a9fe:a9fe::1]:3100",
		"[2002:a83f:8110::1]:3100",
		"[fe80::1]:514",
		"0.0.0.0:514",
	} {
		if err := checkSinkDialAddress(bad); err == nil {
			t.Errorf("expected checkSinkDialAddress(%q) to block", bad)
		}
	}
	for _, ok := range []string{
		"127.0.0.1:3100",
		"[::1]:3100",
		"[::1]",
		"10.255.0.1:514",
		"192.168.1.25:3100",
	} {
		if err := checkSinkDialAddress(ok); err != nil {
			t.Errorf("expected checkSinkDialAddress(%q) to allow, got %v", ok, err)
		}
	}
}

func TestMaskSinkTargetHidesBareQueryTokens(t *testing.T) {
	raw := "https://logs.example.com/push?bareSecretToken12345&key=val999"
	masked := maskSinkTarget(raw)
	if strings.Contains(masked, "bareSecretToken12345") || strings.Contains(masked, "val999") {
		t.Fatalf("maskSinkTarget leaked query secret: %q", masked)
	}
	if !strings.Contains(masked, "?"+sinkMask+"&key="+sinkMask) {
		t.Fatalf("unexpected masked target: %q", masked)
	}
}

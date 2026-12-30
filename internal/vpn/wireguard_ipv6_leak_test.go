package vpn

import (
	"crypto/rand"
	"encoding/base64"
	"testing"
)

func TestValidateWireGuardWarnsOnIPv6LeakEvenWithInterfaceIPv6(t *testing.T) {
	priv := make([]byte, 32)
	pub := make([]byte, 32)
	_, _ = rand.Read(priv)
	_, _ = rand.Read(pub)
	priv[0] &= 248
	priv[31] = (priv[31] & 127) | 64

	cfg := "[Interface]\n" +
		"PrivateKey = " + base64.StdEncoding.EncodeToString(priv) + "\n" +
		"Address = 10.64.0.2/32, fc00:bbbb::2/128\n" +
		"DNS = 10.64.0.1\n\n" +
		"[Peer]\n" +
		"PublicKey = " + base64.StdEncoding.EncodeToString(pub) + "\n" +
		"Endpoint = 198.51.100.10:51820\n" +
		"AllowedIPs = 0.0.0.0/0\n"

	rep := ParseAndValidateWireGuard(cfg)
	found := false
	for _, f := range rep.Findings {
		if f.Code == "ipv6_leak" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected ipv6_leak warning when interface has IPv6 address but AllowedIPs lacks ::/0; findings=%+v", rep.Findings)
	}
}

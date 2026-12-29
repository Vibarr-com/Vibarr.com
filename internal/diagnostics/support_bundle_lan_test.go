package diagnostics_test

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/logring"
)

func TestSupportBundleMasksLanAddresses(t *testing.T) {
	ring := logring.New(64)
	lines := map[string]string{
		"192.168.1.50":            "dial tcp 192.168.1.50:8989: connect: connection refused",
		"10.1.2.3":                "GET http://10.1.2.3:9117/api failed",
		"172.20.4.9":              "peer 172.20.4.9 timed out",
		"169.254.10.20":           "listening on 169.254.10.20",
		"100.64.7.8":              "tunnel address 100.64.7.8 is up",
		"fe80::1c2b:3aff:fe4d:5e": "bind [fe80::1c2b:3aff:fe4d:5e%eth0]:8080",
		"fd12:3456:789a::10":      "dial tcp [fd12:3456:789a::10]:443: i/o timeout",
	}
	for _, l := range lines {
		ring.Append("error", "net", l, nil)
	}
	ring.Append("info", "net", "public 8.8.8.8 and loopback 127.0.0.1 stay, version 10.1.2 stays", nil)

	zipBytes, _, err := diagnostics.BuildSupportBundle(context.Background(), nil, diagnostics.SupportBundleOptions{
		AppVersion:   "test",
		DoctorReport: &diagnostics.DoctorReport{},
		LogRing:      ring,
		LogDir:       t.TempDir(),
	})
	if err != nil {
		t.Fatalf("BuildSupportBundle: %v", err)
	}
	for needle := range lines {
		if err := diagnostics.VerifySupportBundleZip(zipBytes, []string{needle}); err != nil {
			t.Errorf("%v", err)
		}
	}
	for _, keep := range []string{"8.8.8.8", "127.0.0.1", "version 10.1.2 stays"} {
		if diagnostics.VerifySupportBundleZip(zipBytes, []string{keep}) == nil {
			t.Errorf("%q was masked but is not private", keep)
		}
	}
}

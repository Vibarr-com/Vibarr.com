package api

import (
	"net/netip"
	"strings"
	"testing"
)

func TestBuiltinCloudflareRangesAreDatedAndWellFormed(t *testing.T) {
	r := builtinCloudflareRanges()
	if r.Updated != cloudflareRangesSnapshotDate || r.Source != "builtin" {
		t.Fatalf("builtin snapshot metadata = %q %q", r.Updated, r.Source)
	}
	if len(r.V4) < 10 || len(r.V6) < 5 {
		t.Fatalf("builtin snapshot has %d IPv4 and %d IPv6 ranges", len(r.V4), len(r.V6))
	}
	if !r.contains(netip.MustParseAddr("104.16.0.1")) || !r.contains(netip.MustParseAddr("2606:4700::1111")) {
		t.Fatal("builtin snapshot does not contain well-known edge addresses")
	}
	for _, outside := range []string{"203.0.113.9", "192.168.1.10", "127.0.0.1", "10.0.0.1", "2001:db8::1", "::1"} {
		if r.contains(netip.MustParseAddr(outside)) {
			t.Fatalf("builtin snapshot must not contain %s", outside)
		}
	}
	if !r.contains(netip.MustParseAddr("::ffff:104.16.0.1")) {
		t.Fatal("an IPv4-mapped IPv6 peer must match the IPv4 ranges")
	}
}

func TestCloudflareRangeListRefusesEmptyMalformedOrAbsurdResults(t *testing.T) {
	good := "173.245.48.0/20\n103.21.244.0/22\n\n104.16.0.0/13\n"
	got, err := parseCloudflareRangeList([]byte(good), false)
	if err != nil || len(got) != 3 {
		t.Fatalf("valid list: %v %v", got, err)
	}
	if _, err := parseCloudflareRangeList([]byte("2400:cb00::/32\r\n2606:4700::/32\r\n"), true); err != nil {
		t.Fatalf("valid IPv6 list with CRLF line ends: %v", err)
	}

	bad := map[string]string{
		"empty":               "",
		"blank lines only":    "\n\n \n",
		"html page":           "<html><body>Just a moment...</body></html>",
		"one bad line":        "173.245.48.0/20\nnot-a-range\n",
		"bare address":        "173.245.48.1\n",
		"everything":          "0.0.0.0/0\n",
		"too broad":           "104.0.0.0/7\n",
		"private":             "173.245.48.0/20\n192.168.0.0/16\n",
		"loopback":            "127.0.0.0/8\n",
		"carrier grade nat":   "100.64.0.0/10\n",
		"link local":          "169.254.0.0/16\n",
		"wrong family":        "2400:cb00::/32\n",
		"host bits set":       "173.245.48.1/20\n",
		"trailing junk":       "173.245.48.0/20 # edge\n",
		"too many":            strings.Repeat("173.245.48.0/20\n", cloudflareRangesMaxEntries+1),
		"oversized":           strings.Repeat("173.245.48.0/20\n", 1) + strings.Repeat(" ", cloudflareRangesMaxBytes),
		"zone in address":     "fe80::1%eth0/64\n",
		"ipv4 mapped in list": "::ffff:10.0.0.0/104\n",
	}
	for name, body := range bad {
		if got, err := parseCloudflareRangeList([]byte(body), false); err == nil {
			t.Errorf("IPv4 list %q accepted as %v", name, got)
		}
	}
	for name, body := range map[string]string{
		"everything v6": "::/0\n",
		"too broad v6":  "2000::/3\n",
		"unique local":  "fd00::/8\n",
		"link local v6": "fe80::/10\n",
		"wrong family":  "173.245.48.0/20\n",
		"ipv4 mapped":   "::ffff:0:0/96\n",
	} {
		if got, err := parseCloudflareRangeList([]byte(body), true); err == nil {
			t.Errorf("IPv6 list %q accepted as %v", name, got)
		}
	}
}

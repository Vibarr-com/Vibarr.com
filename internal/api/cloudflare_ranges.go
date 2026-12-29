package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// Cloudflare publishes the address ranges its edge connects from as two plain-text lists. A
// snapshot ships with Vibarr; the owner can refresh it on demand when Cloudflare sits in front
// of a reverse proxy or forwarded port, which is the only setup that needs the ranges.
const (
	cloudflareRangesSnapshotDate = "2026-12-14"
	cloudflareRangesV4URL        = "https://www.cloudflare.com/ips-v4"
	cloudflareRangesV6URL        = "https://www.cloudflare.com/ips-v6"
	cloudflareRangesMaxBytes     = 16 << 10
	cloudflareRangesMaxEntries   = 200
	cloudflareRangesMinBitsV4    = 8
	cloudflareRangesMinBitsV6    = 16
)

var (
	builtinCloudflareV4 = []string{
		"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22", "141.101.64.0/18",
		"108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20", "197.234.240.0/22", "198.41.128.0/17",
		"162.158.0.0/15", "104.16.0.0/13", "104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
	}
	builtinCloudflareV6 = []string{
		"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32",
		"2a06:98c0::/29", "2c0f:f248::/32",
	}
	carrierGradeNAT = netip.MustParsePrefix("100.64.0.0/10")
)

type cloudflareRanges struct {
	V4      []netip.Prefix `json:"v4"`
	V6      []netip.Prefix `json:"v6"`
	Updated string         `json:"updated"`
	Source  string         `json:"source"`
}

func builtinCloudflareRanges() cloudflareRanges {
	r := cloudflareRanges{Updated: cloudflareRangesSnapshotDate, Source: "builtin"}
	for _, s := range builtinCloudflareV4 {
		r.V4 = append(r.V4, netip.MustParsePrefix(s))
	}
	for _, s := range builtinCloudflareV6 {
		r.V6 = append(r.V6, netip.MustParsePrefix(s))
	}
	return r
}

func (r cloudflareRanges) contains(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	list := r.V6
	if addr.Is4() {
		list = r.V4
	}
	for _, p := range list {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// usable reports whether a stored list still passes the same checks a downloaded one must pass.
func (r cloudflareRanges) usable() bool {
	return validateCloudflarePrefixes(r.V4, false) == nil && validateCloudflarePrefixes(r.V6, true) == nil
}

func validateCloudflarePrefixes(list []netip.Prefix, wantV6 bool) error {
	if len(list) == 0 {
		return errors.New("the list is empty")
	}
	if len(list) > cloudflareRangesMaxEntries {
		return fmt.Errorf("the list has more than %d entries", cloudflareRangesMaxEntries)
	}
	minBits := cloudflareRangesMinBitsV4
	if wantV6 {
		minBits = cloudflareRangesMinBitsV6
	}
	for _, p := range list {
		a := p.Addr()
		if !p.IsValid() || a.Zone() != "" || a.Is4In6() || a.Is6() != wantV6 || p != p.Masked() {
			return fmt.Errorf("%s is not a clean range of the expected address family", p)
		}
		if p.Bits() < minBits {
			return fmt.Errorf("%s is too broad to be an edge range", p)
		}
		if !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || carrierGradeNAT.Contains(a) {
			return fmt.Errorf("%s is not a public range", p)
		}
	}
	return nil
}

// parseCloudflareRangeList validates one published list: every non-blank line must be a clean
// public CIDR of the expected family; an empty, oversized or implausible list is refused whole.
func parseCloudflareRangeList(body []byte, wantV6 bool) ([]netip.Prefix, error) {
	if len(body) > cloudflareRangesMaxBytes {
		return nil, errors.New("the list is larger than expected")
	}
	var out []netip.Prefix
	for _, line := range bytes.Split(body, []byte("\n")) {
		s := strings.TrimSpace(string(line))
		if s == "" {
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, errors.New("the list contains a line that is not an address range")
		}
		out = append(out, p)
		if len(out) > cloudflareRangesMaxEntries {
			break
		}
	}
	if err := validateCloudflarePrefixes(out, wantV6); err != nil {
		return nil, err
	}
	return out, nil
}

func fetchCloudflareRangeList(ctx context.Context, client *http.Client, url string, wantV6 bool) ([]netip.Prefix, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/plain")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the list answered with status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, cloudflareRangesMaxBytes+1))
	if err != nil {
		return nil, err
	}
	return parseCloudflareRangeList(body, wantV6)
}

// fetchCloudflareRanges downloads and validates both lists. Either list failing fails the whole
// refresh, so a half-updated set is never used.
func fetchCloudflareRanges(ctx context.Context, client *http.Client, v4URL, v6URL string, now time.Time) (cloudflareRanges, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	v4, err := fetchCloudflareRangeList(ctx, client, v4URL, false)
	if err != nil {
		return cloudflareRanges{}, fmt.Errorf("IPv4 list: %w", err)
	}
	v6, err := fetchCloudflareRangeList(ctx, client, v6URL, true)
	if err != nil {
		return cloudflareRanges{}, fmt.Errorf("IPv6 list: %w", err)
	}
	return cloudflareRanges{V4: v4, V6: v6, Updated: now.UTC().Format("2006-01-02"), Source: "refreshed"}, nil
}

package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// ErrUnsafeURL is returned when an outbound URL or resolved IP violates SSRF policy.
var ErrUnsafeURL = errors.New("outbound URL is not allowed")

var (
	cgnatPrefix      = netip.MustParsePrefix("100.64.0.0/10")
	linkLocalV4      = netip.MustParsePrefix("169.254.0.0/16")
	linkLocalV6      = netip.MustParsePrefix("fe80::/10")
	uniqueLocalV6    = netip.MustParsePrefix("fc00::/7")
	unspecifiedV4    = netip.MustParsePrefix("0.0.0.0/8")
	multicastV4      = netip.MustParsePrefix("224.0.0.0/4")
	multicastV6      = netip.MustParsePrefix("ff00::/8")
	benchmarkV4      = netip.MustParsePrefix("198.18.0.0/15")
	ietfProtocolV4   = netip.MustParsePrefix("192.0.0.0/24")
	reservedV4       = netip.MustParsePrefix("240.0.0.0/4") // includes 255.255.255.255 broadcast
	sixToFourV6      = netip.MustParsePrefix("2002::/16")
	teredoV6         = netip.MustParsePrefix("2001::/32")
	siteLocalV6      = netip.MustParsePrefix("fec0::/10")
	ipv4CompatV6     = netip.MustParsePrefix("::/96")
	ipv4TranslatedV6 = netip.MustParsePrefix("::ffff:0:0:0/96")
	nat64WellKnown   = netip.MustParsePrefix("64:ff9b::/96")
	nat64LocalUse    = netip.MustParsePrefix("64:ff9b:1::/48")
	nat64LocalUse96  = netip.MustParsePrefix("64:ff9b:1::/96")

	imdsV4        = netip.MustParseAddr("169.254.169.254")
	ecsTaskMetaV4 = netip.MustParseAddr("169.254.170.2")
	awsIMDSv6     = netip.MustParseAddr("fd00:ec2::254")
	alibabaIMDSv4 = netip.MustParseAddr("100.100.100.200")
	azureWireV4   = netip.MustParseAddr("168.63.129.16")

	rfc1918Prefixes = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
	}
)

func policyErr(sentinel error, msg string) error {
	if sentinel == nil || sentinel == ErrUnsafeURL {
		return fmt.Errorf("%w: %s", ErrUnsafeURL, msg)
	}
	return fmt.Errorf("%w: %s", errors.Join(sentinel, ErrUnsafeURL), msg)
}

// IsPrivateNetworkAddr reports whether addr belongs to RFC1918, carrier-grade NAT / Tailscale
// (100.64.0.0/10), or IPv6 Unique Local Addresses (fc00::/7).
func IsPrivateNetworkAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if uniqueLocalV6.Contains(addr) || cgnatPrefix.Contains(addr) {
		return true
	}
	for _, p := range rfc1918Prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// CheckPublicIP verifies that addr is a globally routable public IP address.
func CheckPublicIP(addr netip.Addr) error {
	return CheckPeerIP(addr, false, false, false)
}

// CheckPeerIP validates a resolved or literal target IP against SSRF rules.
func CheckPeerIP(addr netip.Addr, allowPrivate, requirePrivateForHTTP, allowLoopback bool) error {
	return CheckPeerIPWithError(addr, allowPrivate, requirePrivateForHTTP, allowLoopback, ErrUnsafeURL)
}

// CheckPeerIPWithError validates addr and wraps sentinel (alongside ErrUnsafeURL) on failure.
func CheckPeerIPWithError(addr netip.Addr, allowPrivate, requirePrivateForHTTP, allowLoopback bool, sentinel error) error {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return policyErr(sentinel, "invalid IP address")
	}
	// Prefix matching ignores scoped addresses, so a zone would slip past every range below.
	if addr.Zone() != "" {
		return policyErr(sentinel, "IPv6 addresses with a zone are not allowed")
	}
	// Permanently block cloud metadata endpoints even when private network access is enabled.
	if addr == imdsV4 || addr == ecsTaskMetaV4 || addr == awsIMDSv6 || addr == alibabaIMDSv4 || addr == azureWireV4 {
		return policyErr(sentinel, "cloud metadata addresses are permanently blocked")
	}
	// Outside its first /96 the local-use NAT64 block can hold the IPv4 target at any offset.
	if nat64LocalUse.Contains(addr) && !nat64LocalUse96.Contains(addr) {
		return policyErr(sentinel, "reserved network addresses are blocked")
	}
	// Unwrap NAT64, IPv4-compatible, and IPv4-translated embedded IPv4 targets before IPv6 rules.
	if addr.Is6() && (nat64WellKnown.Contains(addr) || nat64LocalUse96.Contains(addr) ||
		ipv4TranslatedV6.Contains(addr) ||
		(ipv4CompatV6.Contains(addr) && !addr.IsUnspecified() && !addr.IsLoopback())) {
		b := addr.As16()
		embedded := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		return CheckPeerIPWithError(embedded, allowPrivate, requirePrivateForHTTP, allowLoopback, sentinel)
	}
	if addr.IsLoopback() {
		if allowLoopback {
			return nil
		}
		return policyErr(sentinel, "loopback addresses are not allowed")
	}
	if addr.IsUnspecified() || unspecifiedV4.Contains(addr) {
		return policyErr(sentinel, "unspecified IP address is not allowed")
	}
	if linkLocalV4.Contains(addr) || linkLocalV6.Contains(addr) || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return policyErr(sentinel, "link-local and cloud metadata addresses are blocked")
	}
	if multicastV4.Contains(addr) || multicastV6.Contains(addr) || addr.IsMulticast() ||
		benchmarkV4.Contains(addr) || ietfProtocolV4.Contains(addr) || reservedV4.Contains(addr) ||
		sixToFourV6.Contains(addr) || teredoV6.Contains(addr) || siteLocalV6.Contains(addr) {
		return policyErr(sentinel, "reserved network addresses are blocked")
	}
	isPrivate := IsPrivateNetworkAddr(addr)
	if isPrivate && !allowPrivate {
		return policyErr(sentinel, "private/LAN/Tailscale addresses are not allowed")
	}
	if requirePrivateForHTTP && !isPrivate {
		return policyErr(sentinel, "plaintext http:// is only permitted for private LAN/Tailscale addresses; use https:// for public hosts")
	}
	return nil
}

// IsBlockedHostname reports whether host is a local, internal, or cloud metadata hostname.
func IsBlockedHostname(host string, allowPrivate, allowLoopback bool) bool {
	low := strings.TrimSuffix(strings.ToLower(foldHost(strings.TrimSpace(host))), ".")
	if low == "" {
		return true
	}
	if _, err := netip.ParseAddr(strings.TrimSpace(host)); err != nil && endsInNumericLabel(low) {
		return true
	}
	switch low {
	case "metadata.google.internal", "metadata.goog", "metadata", "instance-data":
		return true
	}
	if strings.HasSuffix(low, ".metadata.google.internal") {
		return true
	}
	if !allowLoopback && (low == "localhost" || strings.HasSuffix(low, ".localhost")) {
		return true
	}
	if !allowPrivate && !allowLoopback {
		if !strings.Contains(low, ".") ||
			strings.HasSuffix(low, ".local") ||
			strings.HasSuffix(low, ".internal") ||
			strings.HasSuffix(low, ".lan") ||
			strings.HasSuffix(low, ".home.arpa") {
			return true
		}
	}
	return false
}

// foldHost maps compatibility characters (full-width or circled letters and digits,
// ideographic dots) to the ASCII a browser or resolver would read them as, and drops
// the invisible characters they skip.
func foldHost(host string) string {
	for i := 0; i < len(host); i++ {
		if host[i] >= 0x80 {
			folded := strings.ReplaceAll(norm.NFKC.String(host), "\u3002", ".")
			return strings.Map(func(r rune) rune {
				if unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Variation_Selector, r) ||
					unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) {
					return -1
				}
				return r
			}, folded)
		}
	}
	return host
}

// endsInNumericLabel reports whether the last label of host is a decimal, octal or hex number.
// Browsers and system resolvers read such a host as an IPv4 address (127.1, 0x7f.0.0.1,
// 2130706433), so it is never a real DNS name.
func endsInNumericLabel(host string) bool {
	last := host[strings.LastIndexByte(host, '.')+1:]
	if last == "" {
		return false
	}
	digits := "0123456789"
	if strings.HasPrefix(last, "0x") {
		last, digits = last[2:], "0123456789abcdef"
	}
	return strings.Trim(last, digits) == ""
}

// ValidatePublicHTTPSURL validates that raw is a well-formed public https:// URL without
// userinfo, control characters, local/metadata hostnames, or non-public literal IPs.
func ValidatePublicHTTPSURL(raw string, maxLen int) (*url.URL, error) {
	return ValidatePublicURL(raw, maxLen, false)
}

// ValidatePublicURL validates a public https:// URL (allowing http:// loopback only when
// allowLoopback is explicitly enabled in unit tests).
func ValidatePublicURL(raw string, maxLen int, allowLoopback bool) (*url.URL, error) {
	if maxLen <= 0 {
		maxLen = 1024
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxLen {
		return nil, policyErr(ErrUnsafeURL, fmt.Sprintf("URL must be between 1 and %d characters", maxLen))
	}
	for _, r := range trimmed {
		if r <= 0x20 || r == 0x7f {
			return nil, policyErr(ErrUnsafeURL, "URL contains whitespace or control characters")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, policyErr(ErrUnsafeURL, "invalid URL syntax")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(allowLoopback && scheme == "http") {
		return nil, policyErr(ErrUnsafeURL, "only https:// URLs are supported")
	}
	if u.User != nil {
		return nil, policyErr(ErrUnsafeURL, "URL must not include embedded credentials")
	}
	if u.Fragment != "" {
		return nil, policyErr(ErrUnsafeURL, "URL must not include a fragment")
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return nil, policyErr(ErrUnsafeURL, "missing hostname")
	}
	if addr, perr := netip.ParseAddr(host); perr == nil {
		if err := CheckPeerIP(addr, false, false, allowLoopback); err != nil {
			return nil, err
		}
		if scheme == "http" && !addr.Unmap().IsLoopback() {
			return nil, policyErr(ErrUnsafeURL, "only https:// URLs are supported")
		}
	} else {
		if IsBlockedHostname(host, false, allowLoopback) {
			return nil, policyErr(ErrUnsafeURL, "local or internal hostnames are not allowed")
		}
		if scheme == "http" && strings.ToLower(host) != "localhost" {
			return nil, policyErr(ErrUnsafeURL, "only https:// URLs are supported")
		}
	}
	u.Scheme = scheme
	return u, nil
}

// ClientConfig configures an SSRF-guarded HTTP client.
type ClientConfig struct {
	Timeout                time.Duration
	ResponseHeaderTimeout  time.Duration
	MaxResponseHeaderBytes int64
	AllowPrivate           bool
	RequirePrivateForHTTP  bool
	AllowLoopback          bool
	HTTPSOnly              bool
	MaxRedirects           int
	PoolTag                string
	SentinelErr            error
	LookupIPAddr           func(ctx context.Context, host string) ([]net.IPAddr, error)
}

type transportPoolKey struct {
	allowPrivate           bool
	requirePrivateForHTTP  bool
	allowLoopback          bool
	respHeaderTimeout      time.Duration
	maxResponseHeaderBytes int64
	poolTag                string
}

var (
	transportMu    sync.Mutex
	transportCache = make(map[transportPoolKey]*http.Transport)
)

func buildTransport(cfg ClientConfig) *http.Transport {
	lookup := cfg.LookupIPAddr
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	sentinel := cfg.SentinelErr
	if sentinel == nil {
		sentinel = ErrUnsafeURL
	}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		Proxy:                  nil,
		MaxIdleConns:           32,
		MaxIdleConnsPerHost:    8,
		IdleConnTimeout:        60 * time.Second,
		TLSHandshakeTimeout:    10 * time.Second,
		ExpectContinueTimeout:  1 * time.Second,
		ResponseHeaderTimeout:  cfg.ResponseHeaderTimeout,
		MaxResponseHeaderBytes: cfg.MaxResponseHeaderBytes,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			cleanHost := strings.Trim(host, "[]")
			if ipLit, perr := netip.ParseAddr(cleanHost); perr == nil {
				if err := CheckPeerIPWithError(ipLit, cfg.AllowPrivate, cfg.RequirePrivateForHTTP, cfg.AllowLoopback, sentinel); err != nil {
					return nil, err
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(ipLit.Unmap().String(), port))
			}
			if IsBlockedHostname(cleanHost, cfg.AllowPrivate, cfg.AllowLoopback) {
				return nil, policyErr(sentinel, "blocked local or metadata hostname")
			}
			ips, err := lookup(ctx, cleanHost)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, policyErr(sentinel, "host did not resolve")
			}
			allowedIPs := make([]string, 0, len(ips))
			var lastPolicyErr error
			for _, ip := range ips {
				parsed, ok := netip.AddrFromSlice(ip.IP)
				if !ok {
					continue
				}
				if err := CheckPeerIPWithError(parsed, cfg.AllowPrivate, cfg.RequirePrivateForHTTP, cfg.AllowLoopback, sentinel); err != nil {
					lastPolicyErr = err
					continue
				}
				allowedIPs = append(allowedIPs, parsed.Unmap().String())
			}
			if len(allowedIPs) == 0 {
				if lastPolicyErr != nil {
					return nil, lastPolicyErr
				}
				return nil, policyErr(sentinel, "no permitted IP address resolved")
			}
			var lastDialErr error
			for _, ipStr := range allowedIPs {
				conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ipStr, port))
				if derr == nil {
					return conn, nil
				}
				lastDialErr = derr
				if ctx.Err() != nil {
					break
				}
			}
			return nil, lastDialErr
		},
	}
	return tr
}

func getPooledTransport(cfg ClientConfig) *http.Transport {
	if cfg.LookupIPAddr != nil {
		return buildTransport(cfg)
	}
	key := transportPoolKey{
		allowPrivate:           cfg.AllowPrivate,
		requirePrivateForHTTP:  cfg.RequirePrivateForHTTP,
		allowLoopback:          cfg.AllowLoopback,
		respHeaderTimeout:      cfg.ResponseHeaderTimeout,
		maxResponseHeaderBytes: cfg.MaxResponseHeaderBytes,
		poolTag:                cfg.PoolTag,
	}
	transportMu.Lock()
	defer transportMu.Unlock()
	if tr, ok := transportCache[key]; ok {
		return tr
	}
	tr := buildTransport(cfg)
	transportCache[key] = tr
	return tr
}

// NewHTTPClient builds an HTTP client backed by a dial-time IP guard, Proxy: nil, and bounded
// redirect enforcement (preventing DNS rebinding, environment proxy hijacking, and https->http downgrade).
func NewHTTPClient(cfg ClientConfig) *http.Client {
	sentinel := cfg.SentinelErr
	if sentinel == nil {
		sentinel = ErrUnsafeURL
	}
	tr := getPooledTransport(cfg)
	return &http.Client{
		Transport: tr,
		Timeout:   cfg.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if cfg.MaxRedirects <= 0 {
				return http.ErrUseLastResponse
			}
			if len(via) > cfg.MaxRedirects {
				return policyErr(sentinel, fmt.Sprintf("stopped after %d redirects", cfg.MaxRedirects))
			}
			if req.URL == nil {
				return policyErr(sentinel, "redirect missing target URL")
			}
			if req.URL.User != nil {
				return policyErr(sentinel, "redirect URL must not include embedded credentials")
			}
			scheme := strings.ToLower(req.URL.Scheme)
			if scheme != "https" && scheme != "http" {
				return policyErr(sentinel, "redirect used unsupported URL scheme")
			}
			for _, prev := range via {
				if prev.URL != nil && strings.EqualFold(prev.URL.Scheme, "https") && scheme != "https" {
					return policyErr(sentinel, "HTTPS to HTTP redirect downgrade is not allowed")
				}
			}
			if cfg.HTTPSOnly && scheme != "https" && !(cfg.AllowLoopback && scheme == "http") {
				return policyErr(sentinel, "redirect target must use https://")
			}
			host := strings.TrimSpace(req.URL.Hostname())
			if host == "" {
				return policyErr(sentinel, "redirect missing hostname")
			}
			if ipLit, perr := netip.ParseAddr(host); perr == nil {
				if err := CheckPeerIPWithError(ipLit, cfg.AllowPrivate, scheme == "http" && cfg.RequirePrivateForHTTP, cfg.AllowLoopback, sentinel); err != nil {
					return err
				}
			} else if IsBlockedHostname(host, cfg.AllowPrivate, cfg.AllowLoopback) {
				return policyErr(sentinel, "redirect target hostname is not allowed")
			}
			if len(via) > 0 && via[0].URL != nil && !strings.EqualFold(via[0].URL.Host, req.URL.Host) {
				req.Header.Del("Authorization")
				req.Header.Del("Cookie")
			}
			return nil
		},
	}
}

// NewPublicHTTPClient creates an HTTPS-only public internet HTTP client (allowPrivate=false,
// Proxy: nil, dial-time SSRF validation on every hop, and up to maxRedirects HTTPS redirects).
func NewPublicHTTPClient(timeout time.Duration, maxRedirects int) *http.Client {
	hdrTimeout := 10 * time.Second
	if timeout > 0 && timeout < hdrTimeout {
		hdrTimeout = timeout
	}
	return NewHTTPClient(ClientConfig{
		Timeout:                timeout,
		ResponseHeaderTimeout:  hdrTimeout,
		MaxResponseHeaderBytes: 64 << 10,
		AllowPrivate:           false,
		RequirePrivateForHTTP:  false,
		AllowLoopback:          false,
		HTTPSOnly:              true,
		MaxRedirects:           maxRedirects,
	})
}

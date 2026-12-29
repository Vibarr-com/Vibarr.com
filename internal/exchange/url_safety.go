package exchange

import (
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/netguard"
)

// ValidatePeerURL validates a remote Vibarr peer base URL.
// By default only public https:// URLs are permitted. When allowPrivate is true (for Tailscale,
// WireGuard, or LAN peering), RFC1918/CGNAT hosts are allowed and http:// is restricted strictly
// to verified private/LAN/Tailscale addresses (never public internet IPs). Loopback and cloud
// metadata endpoints (including IPv4/IPv6 IMDS and NAT64-wrapped targets) are permanently blocked.
func ValidatePeerURL(raw string, allowPrivate bool) (*url.URL, error) {
	return validatePeerURLInternal(raw, allowPrivate, false)
}

func validatePeerURLInternal(raw string, allowPrivate, allowLoopback bool) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 512 {
		return nil, fmt.Errorf("%w: URL must be between 1 and 512 characters", ErrUnsafePeerURL)
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return nil, fmt.Errorf("%w: URL contains control characters", ErrUnsafePeerURL)
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid URL syntax", ErrUnsafePeerURL)
	}
	scheme := strings.ToLower(u.Scheme)
	isHTTP := scheme == "http"
	if scheme != "https" && !(allowPrivate && isHTTP) {
		if isHTTP {
			return nil, fmt.Errorf("%w: HTTPS is required unless LAN/Tailscale private peering is enabled", ErrUnsafePeerURL)
		}
		return nil, fmt.Errorf("%w: only https:// URLs are supported", ErrUnsafePeerURL)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: URL must not include embedded credentials", ErrUnsafePeerURL)
	}
	if u.Fragment != "" || u.RawQuery != "" {
		return nil, fmt.Errorf("%w: server base URL must not include query parameters or fragments", ErrUnsafePeerURL)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return nil, fmt.Errorf("%w: missing hostname", ErrUnsafePeerURL)
	}
	lowHost := strings.ToLower(host)
	if !allowLoopback && (lowHost == "localhost" || strings.HasSuffix(lowHost, ".localhost")) {
		return nil, fmt.Errorf("%w: localhost cannot be used as a peer server", ErrUnsafePeerURL)
	}
	if netguard.IsBlockedHostname(host, true, allowLoopback) {
		return nil, fmt.Errorf("%w: blocked local or metadata hostname", ErrUnsafePeerURL)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if err := checkPeerIP(addr, allowPrivate, isHTTP, allowLoopback); err != nil {
			return nil, err
		}
	}
	u.Scheme = scheme
	u.Path = strings.TrimRight(u.Path, "/")
	return u, nil
}

func checkPeerIP(addr netip.Addr, allowPrivate, requirePrivateForHTTP, allowLoopback bool) error {
	return netguard.CheckPeerIPWithError(addr, allowPrivate, requirePrivateForHTTP, allowLoopback, ErrUnsafePeerURL)
}

// newSafeHTTPClient creates an HTTP client backed by a pooled transport that re-validates
// every resolved IP at dial time (preventing DNS rebinding), blocks plaintext HTTP to public
// hosts, disables environment proxies, and refuses HTTP redirects.
func newSafeHTTPClient(timeout time.Duration, allowPrivate, isHTTP, allowLoopback bool) *http.Client {
	return newSafeHTTPClientWithHeaderTimeout(timeout, allowPrivate, isHTTP, allowLoopback, false)
}

func newSafeHTTPClientWithHeaderTimeout(timeout time.Duration, allowPrivate, isHTTP, allowLoopback, withRespHeaderTimeout bool) *http.Client {
	var hdrTimeout time.Duration
	if withRespHeaderTimeout {
		hdrTimeout = 20 * time.Second
	}
	return netguard.NewHTTPClient(netguard.ClientConfig{
		Timeout:               timeout,
		ResponseHeaderTimeout: hdrTimeout,
		AllowPrivate:          allowPrivate,
		RequirePrivateForHTTP: isHTTP,
		AllowLoopback:         allowLoopback,
		MaxRedirects:          0,
		PoolTag:               "exchange",
		SentinelErr:           ErrUnsafePeerURL,
	})
}

// isValidRemoteItemID accepts opaque peer item identifiers (1-64 URL-safe ASCII chars).
func isValidRemoteItemID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// sanitizeRemotePosterURL returns raw only if it is a safe public HTTPS image URL without
// credentials, private/local hosts, or sensitive query parameters; otherwise returns "".
func sanitizeRemotePosterURL(raw string) string {
	u, err := netguard.ValidatePublicHTTPSURL(raw, 512)
	if err != nil {
		return ""
	}
	for k := range u.Query() {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "apikey", "api_key", "token", "pass", "password", "key", "secret":
			return ""
		}
	}
	return u.String()
}

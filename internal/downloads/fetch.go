package downloads

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/nntp"
)

const (
	maxTorrentBytes = 10 << 20 // 10 MiB cap for .torrent downloads
	// An NZB larger than the built-in engine can read is refused when it is fetched, with one
	// clear reason, instead of being fetched and then refused later.
	maxNZBBytes = nntp.MaxNZBBytes
)

// errPolicyRejected marks a fetch failure that must NOT fall back to URL-pushing to the client.
var errPolicyRejected = errors.New("release payload rejected by security/content policy")

var (
	nat64WellKnownPrefix = netip.MustParsePrefix("64:ff9b::/96")
	localNAT64Prefix     = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFourPrefix      = netip.MustParsePrefix("2002::/16")
	cgnatPrefix          = netip.MustParsePrefix("100.64.0.0/10")
)

func unwrapReleaseAddr(a netip.Addr) (netip.Addr, bool) {
	a = a.Unmap()
	b := a.As16()
	switch {
	case localNAT64Prefix.Contains(a):
		return a, true
	case nat64WellKnownPrefix.Contains(a):
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), false
	case sixToFourPrefix.Contains(a):
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), false
	}
	return a, false
}

func isReleasePrivateAddr(a netip.Addr) bool {
	u, localNAT64 := unwrapReleaseAddr(a)
	if localNAT64 {
		return true
	}
	return u.IsLoopback() || u.IsPrivate() || u.IsUnspecified() || cgnatPrefix.Contains(u)
}

func isReleaseLoopbackAddr(a netip.Addr) bool {
	u, _ := unwrapReleaseAddr(a)
	return u.IsLoopback()
}

type releaseHostClass struct {
	anyPrivate  bool
	allPrivate  bool
	anyLoopback bool
	allLoopback bool
}

func classifyReleaseHost(ctx context.Context, host string) releaseHostClass {
	host = strings.ToLower(strings.Trim(host, "[]"))
	if host == "" {
		return releaseHostClass{}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		priv := isReleasePrivateAddr(addr)
		loop := isReleaseLoopbackAddr(addr)
		return releaseHostClass{anyPrivate: priv, allPrivate: priv, anyLoopback: loop, allLoopback: loop}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(lookupCtx, "ip", host)
	if err != nil || len(addrs) == 0 {
		return releaseHostClass{}
	}
	cls := releaseHostClass{allPrivate: true, allLoopback: true}
	for _, a := range addrs {
		if isReleasePrivateAddr(a) {
			cls.anyPrivate = true
		} else {
			cls.allPrivate = false
		}
		if isReleaseLoopbackAddr(a) {
			cls.anyLoopback = true
		} else {
			cls.allLoopback = false
		}
	}
	return cls
}

var releaseCrossHostSecretQueryKeys = map[string]bool{
	"apikey":   true,
	"api_key":  true,
	"key":      true,
	"token":    true,
	"passkey":  true,
	"secret":   true,
	"password": true,
}

func releaseFetchCheckRedirect(req *http.Request, via []*http.Request) error {
	var origCls *releaseHostClass
	return releaseFetchCheckRedirectWithOrigin(origCls, req, via)
}

func releaseFetchCheckRedirectWithOrigin(pinnedOrigin *releaseHostClass, req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return fmt.Errorf("%w: too many redirects", errPolicyRejected)
	}
	scheme := strings.ToLower(req.URL.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("%w: blocked redirect to unsupported scheme %q", errPolicyRejected, req.URL.Scheme)
	}
	if len(via) > 0 {
		prev := via[len(via)-1]
		if strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
			return fmt.Errorf("%w: refused https-to-http redirect downgrade", errPolicyRejected)
		}
		if !strings.EqualFold(req.URL.Hostname(), via[0].URL.Hostname()) || !strings.EqualFold(req.URL.Hostname(), prev.URL.Hostname()) {
			var origCls releaseHostClass
			if pinnedOrigin != nil {
				origCls = *pinnedOrigin
			} else {
				origCls = classifyReleaseHost(req.Context(), via[0].URL.Hostname())
			}
			prevCls := classifyReleaseHost(req.Context(), prev.URL.Hostname())
			nextCls := classifyReleaseHost(req.Context(), req.URL.Hostname())
			allowPrivate := origCls.allPrivate && prevCls.allPrivate
			allowLoopback := origCls.allLoopback && prevCls.allLoopback
			if !allowPrivate && nextCls.anyPrivate {
				return fmt.Errorf("%w: blocked redirect from public release host to private/local address", errPolicyRejected)
			}
			if !allowLoopback && nextCls.anyLoopback {
				return fmt.Errorf("%w: blocked redirect from non-loopback release host to loopback address", errPolicyRejected)
			}
		}
		// On a cross-host redirect strip credential headers, Referer (may carry the previous ?apikey=/?passkey=)
		// and any query value that repeats a secret of the first request. The target's own parameters stay.
		if !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			req.Header.Del("Referer")
			req.Header.Del("X-Api-Key")
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
			req.URL.RawQuery = stripOriginSecretsFromQuery(req.URL.RawQuery, via[0])
		}
	}
	return nil
}

// stripOriginSecretsFromQuery removes from rawQuery every pair whose value is a credential the
// first request carried, keeping the order and encoding of the rest.
func stripOriginSecretsFromQuery(rawQuery string, origin *http.Request) string {
	if rawQuery == "" || origin == nil {
		return rawQuery
	}
	secrets := map[string]bool{}
	for k, vals := range origin.URL.Query() {
		if !releaseCrossHostSecretQueryKeys[strings.ToLower(k)] {
			continue
		}
		for _, v := range vals {
			if v != "" {
				secrets[v] = true
			}
		}
	}
	if v := origin.Header.Get("X-Api-Key"); v != "" {
		secrets[v] = true
	}
	if len(secrets) == 0 {
		return rawQuery
	}
	pairs := strings.Split(rawQuery, "&")
	kept := pairs[:0]
	for _, pair := range pairs {
		_, rawVal, _ := strings.Cut(pair, "=")
		val, err := url.QueryUnescape(rawVal)
		if err != nil {
			val = rawVal
		}
		if secrets[val] {
			continue
		}
		kept = append(kept, pair)
	}
	return strings.Join(kept, "&")
}

type fetchedPayload struct {
	Bytes        []byte
	RedirectLink string // set if upstream redirected to a magnet: URI
}

var (
	releaseAWSIMDS6         = netip.MustParseAddr("fd00:ec2::254")
	releaseAzureWireV4      = netip.MustParseAddr("168.63.129.16")
	releaseAlibabaIMDSV4    = netip.MustParseAddr("100.100.100.200")
	releaseLocalNAT64Prefix = netip.MustParsePrefix("64:ff9b:1::/48")
)

// checkReleaseDialAddress blocks cloud metadata / link-local / unspecified / multicast at dial time.
// Loopback & RFC1918 remain permitted because self-hosted indexers (Prowlarr/Jackett) run on LAN/Docker.
func checkReleaseDialAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return fmt.Errorf("%w: invalid dial IP", errPolicyRejected)
	}
	addr = addr.Unmap()
	if addr.Zone() != "" {
		return fmt.Errorf("%w: blocked scoped IPv6 address", errPolicyRejected)
	}
	if releaseLocalNAT64Prefix.Contains(addr) {
		return fmt.Errorf("%w: blocked local NAT64 address", errPolicyRejected)
	}
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return fmt.Errorf("%w: blocked link-local/metadata address", errPolicyRejected)
	}
	if addr == releaseAWSIMDS6 || addr == releaseAzureWireV4 || addr == releaseAlibabaIMDSV4 {
		return fmt.Errorf("%w: blocked metadata address", errPolicyRejected)
	}
	if unwrapped, _ := unwrapReleaseAddr(addr); unwrapped != addr {
		if unwrapped.IsLinkLocalUnicast() || unwrapped.IsLinkLocalMulticast() || unwrapped.IsMulticast() || unwrapped.IsUnspecified() || unwrapped == releaseAzureWireV4 || unwrapped == releaseAlibabaIMDSV4 {
			return fmt.Errorf("%w: blocked translated link-local/metadata address", errPolicyRejected)
		}
	}
	return nil
}

// fetchReleasePayload downloads an HTTP(S) .torrent or .nzb inside Vibarr so download clients
// running behind Gluetun (which cannot reach local Prowlarr/indexers) still receive the file cleanly.
// Handles Location: magnet: redirects, enforces strict size caps & magic-byte validation, and never leaks query secrets.
func fetchReleasePayload(ctx context.Context, protocol, rawLink string) (fetchedPayload, error) {
	return fetchReleasePayloadWithOrigin(ctx, protocol, rawLink, "")
}

// fetchReleasePayloadWithOrigin enforces the same protections as fetchReleasePayload while pinning
// the allowed network scope (public vs private/loopback) to originBaseURL when provided, preventing
// a public indexer from smuggling a private/loopback release link.
func fetchReleasePayloadWithOrigin(ctx context.Context, protocol, rawLink, originBaseURL string) (fetchedPayload, error) {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(rawLink)), "http://") &&
		!strings.HasPrefix(strings.ToLower(strings.TrimSpace(rawLink)), "https://") {
		return fetchedPayload{}, nil
	}

	var maxBytes int64 = maxTorrentBytes
	if protocol == "usenet" {
		maxBytes = maxNZBBytes
	}

	var origCls releaseHostClass
	var pinnedOrigin *releaseHostClass
	if originBaseURL = strings.TrimSpace(originBaseURL); originBaseURL != "" {
		if ou, uerr := url.Parse(originBaseURL); uerr == nil && ou.Hostname() != "" {
			origCls = classifyReleaseHost(ctx, ou.Hostname())
			pinnedOrigin = &origCls
		}
	}
	var linkCls releaseHostClass
	if origURL, uerr := url.Parse(strings.TrimSpace(rawLink)); uerr == nil {
		linkCls = classifyReleaseHost(ctx, origURL.Hostname())
	}
	if pinnedOrigin == nil {
		origCls = linkCls
	}
	var allowPrivateHop, allowLoopbackHop atomic.Bool
	allowPrivateHop.Store(origCls.allPrivate && linkCls.allPrivate)
	allowLoopbackHop.Store(origCls.allLoopback && linkCls.allLoopback)
	dialer := &net.Dialer{
		Timeout:   8 * time.Second,
		KeepAlive: 15 * time.Second,
		Control: func(network, address string, c syscall.RawConn) error {
			if err := checkReleaseDialAddress(address); err != nil {
				return err
			}
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				host = address
			}
			if addr, perr := netip.ParseAddr(strings.Trim(host, "[]")); perr == nil {
				if !allowPrivateHop.Load() && isReleasePrivateAddr(addr) {
					return fmt.Errorf("%w: blocked private/local dial from public release URL", errPolicyRejected)
				}
				if !allowLoopbackHop.Load() && isReleaseLoopbackAddr(addr) {
					return fmt.Errorf("%w: blocked loopback dial from non-loopback release URL", errPolicyRejected)
				}
			}
			return nil
		},
	}

	var magnetRedirect string
	hc := &http.Client{
		Timeout: 25 * time.Second,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   8 * time.Second,
			ResponseHeaderTimeout: 15 * time.Second,
			DisableKeepAlives:     true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if err := releaseFetchCheckRedirectWithOrigin(pinnedOrigin, req, via); err != nil {
				return err
			}
			// Tighten dialer policy when a redirect leaves private or loopback space so a later
			// hop cannot DNS-rebind back to an internal host.
			nextCls := classifyReleaseHost(req.Context(), req.URL.Hostname())
			if !nextCls.allPrivate {
				allowPrivateHop.Store(false)
			}
			if !nextCls.allLoopback {
				allowLoopbackHop.Store(false)
			}
			return nil
		},
	}
	// Intercept Location: magnet: before Go's http client rejects the non-HTTP scheme.
	origCheck := hc.CheckRedirect
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if strings.EqualFold(req.URL.Scheme, "magnet") {
			magnetRedirect = req.URL.String()
			return http.ErrUseLastResponse
		}
		return origCheck(req, via)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawLink, nil)
	if err != nil {
		return fetchedPayload{}, fmt.Errorf("build fetch request: %s", RedactError(err))
	}
	req.Header.Set("User-Agent", "Vibarr/1.0")

	resp, err := hc.Do(req)
	if err != nil {
		if errors.Is(err, errPolicyRejected) {
			return fetchedPayload{}, fmt.Errorf("%w: %s", errPolicyRejected, RedactError(err))
		}
		return fetchedPayload{}, fmt.Errorf("fetch release: %s", RedactError(err))
	}
	defer resp.Body.Close()

	// Check raw Location header on 3xx in case a magnet: redirect was returned directly.
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := strings.TrimSpace(resp.Header.Get("Location"))
		if magnetRedirect != "" {
			loc = magnetRedirect
		}
		if strings.HasPrefix(strings.ToLower(loc), "magnet:") {
			if protocol == "usenet" {
				return fetchedPayload{}, fmt.Errorf("%w: usenet release redirected to magnet URI", errPolicyRejected)
			}
			if err := ValidateReleaseLink("torrent", loc); err != nil {
				return fetchedPayload{}, fmt.Errorf("%w: %v", errPolicyRejected, err)
			}
			return fetchedPayload{RedirectLink: loc}, nil
		}
		return fetchedPayload{}, fmt.Errorf("upstream redirect HTTP %d", resp.StatusCode)
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		ra := strings.TrimSpace(resp.Header.Get("Retry-After"))
		if ra != "" {
			return fetchedPayload{}, fmt.Errorf("%w: indexer rate limited release download (HTTP 429, Retry-After: %s)", errPolicyRejected, ra)
		}
		return fetchedPayload{}, fmt.Errorf("%w: indexer rate limited release download (HTTP 429)", errPolicyRejected)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fetchedPayload{}, fmt.Errorf("%w: indexer rejected release download (HTTP %d — check API key or download quota)", errPolicyRejected, resp.StatusCode)
	}
	if resp.StatusCode == http.StatusNotFound {
		return fetchedPayload{}, fmt.Errorf("%w: release no longer exists on indexer (HTTP 404)", errPolicyRejected)
	}
	if resp.StatusCode == http.StatusGone {
		return fetchedPayload{}, fmt.Errorf("%w: release removed from indexer (HTTP 410)", errPolicyRejected)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fetchedPayload{}, fmt.Errorf("upstream returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return fetchedPayload{}, fmt.Errorf("%w: payload exceeds %d MiB limit", errPolicyRejected, maxBytes>>20)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return fetchedPayload{}, fmt.Errorf("read release payload: %s", RedactError(err))
	}
	if int64(len(raw)) > maxBytes {
		return fetchedPayload{}, fmt.Errorf("%w: payload exceeds %d MiB limit", errPolicyRejected, maxBytes>>20)
	}
	if len(raw) == 0 {
		return fetchedPayload{}, fmt.Errorf("%w: empty release payload", errPolicyRejected)
	}

	// Some Newznab providers serve raw gzipped .nzb payloads without a Content-Encoding header.
	// Decompress transparently while enforcing the same strict maxBytes ceiling against zip bombs.
	if protocol == "usenet" && len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gz, gerr := gzip.NewReader(bytes.NewReader(raw))
		if gerr != nil {
			return fetchedPayload{}, fmt.Errorf("%w: invalid gzipped .nzb payload", errPolicyRejected)
		}
		decompressed, derr := io.ReadAll(io.LimitReader(gz, maxBytes+1))
		_ = gz.Close()
		if derr != nil {
			return fetchedPayload{}, fmt.Errorf("%w: failed to decompress gzipped .nzb payload", errPolicyRejected)
		}
		if int64(len(decompressed)) > maxBytes {
			return fetchedPayload{}, fmt.Errorf("%w: decompressed .nzb exceeds %d MiB limit", errPolicyRejected, maxBytes>>20)
		}
		raw = decompressed
	}

	// Validate content signatures (never trust Content-Type alone)
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	headSlice := trimmed[:minInt(len(trimmed), 8192)]
	lowHead := strings.ToLower(string(headSlice))
	if protocol == "torrent" {
		if len(trimmed) < 10 || trimmed[0] != 'd' || !bytes.Contains(trimmed, []byte("4:info")) {
			if looksLikeHTML(lowHead) {
				return fetchedPayload{}, fmt.Errorf("%w: indexer returned HTML page instead of .torrent", errPolicyRejected)
			}
			return fetchedPayload{}, fmt.Errorf("%w: downloaded file is not a valid bencoded .torrent", errPolicyRejected)
		}
	} else {
		if !strings.Contains(lowHead, "<nzb") {
			if strings.Contains(lowHead, "<error") {
				if detail := extractNewznabXMLError(headSlice); detail != "" {
					return fetchedPayload{}, fmt.Errorf("%w: indexer returned %s", errPolicyRejected, detail)
				}
				return fetchedPayload{}, fmt.Errorf("%w: indexer returned an XML error instead of an NZB", errPolicyRejected)
			}
			if looksLikeHTML(lowHead) {
				return fetchedPayload{}, fmt.Errorf("%w: indexer returned HTML page instead of .nzb", errPolicyRejected)
			}
			return fetchedPayload{}, fmt.Errorf("%w: downloaded file is not a valid .nzb XML document", errPolicyRejected)
		}
	}

	return fetchedPayload{Bytes: raw}, nil
}

func extractNewznabXMLError(head []byte) string {
	var e struct {
		XMLName     xml.Name `xml:"error"`
		Code        string   `xml:"code,attr"`
		Description string   `xml:"description,attr"`
	}
	if err := xml.Unmarshal(head, &e); err != nil {
		return ""
	}
	code := strings.TrimSpace(e.Code)
	desc := strings.TrimSpace(e.Description)
	if code == "" && desc == "" {
		return ""
	}
	if code != "" && desc != "" {
		return fmt.Sprintf("error %s: %s", code, desc)
	}
	if desc != "" {
		return desc
	}
	return "error " + code
}

func looksLikeHTML(lowHead string) bool {
	if len(lowHead) > 2048 {
		lowHead = lowHead[:2048]
	}
	return strings.Contains(lowHead, "<!doctype html") ||
		strings.Contains(lowHead, "<html") ||
		(strings.Contains(lowHead, "<head>") && strings.Contains(lowHead, "<title>"))
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

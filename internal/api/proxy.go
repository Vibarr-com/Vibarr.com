package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/diagnostics"
)

// HostingConfig controls reverse-proxy networking, CSRF trusted origins, subpath Base URL,
// auto-Secure cookies behind HTTPS proxies, and peer-gated ForwardAuth identity headers.
type HostingConfig struct {
	BaseURL          string   `json:"base_url"`           // "" or "/vibarr"
	TrustedProxies   []string `json:"trusted_proxies"`    // CIDRs or IPs (e.g. "127.0.0.1/32", "172.16.0.0/12")
	TrustedOrigins   []string `json:"trusted_origins"`    // Full origins (e.g. "https://vibarr.example.com")
	CookieSecureMode string   `json:"cookie_secure_mode"` // auto | always | never
	ProxyAuthHeader  string   `json:"proxy_auth_header"`  // Remote-User | X-Authentik-Username | X-Forwarded-User
	TrustCloudflare  bool     `json:"trust_cloudflare"`   // allow CF-Connecting-IP when peer is trusted
}

const (
	hostingNamespace = "hosting"
	hostingKey       = "config"
)

var allowedProxyAuthHeaders = map[string]bool{
	"Remote-User":          true,
	"X-Authentik-Username": true,
	"X-Forwarded-User":     true,
}

func DefaultHostingConfig() HostingConfig {
	return HostingConfig{
		BaseURL:          "",
		TrustedProxies:   []string{"127.0.0.1/32", "::1/128"},
		TrustedOrigins:   []string{},
		CookieSecureMode: "auto",
		ProxyAuthHeader:  "Remote-User",
		TrustCloudflare:  false,
	}
}

// isTooBroadProxyPrefix rejects proxy CIDRs wide enough to span large swaths of the public internet
// (< /8 for IPv4, < /32 for IPv6).
func isTooBroadProxyPrefix(p netip.Prefix) bool {
	if p.Addr().Is6() {
		return p.Bits() < 32
	}
	return p.Bits() < 8
}

// hasEmptyOrWideProxies reports whether trusted_proxies is empty or contains an overly broad CIDR.
func (h *hostingState) hasEmptyOrWideProxies() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if len(h.prefixes) == 0 {
		return true
	}
	for _, p := range h.prefixes {
		if isTooBroadProxyPrefix(p) {
			return true
		}
	}
	return false
}

// validateProxiesForProxyAuth checks raw proxy CIDRs before allowing proxy_auth to stay enabled.
func validateProxiesForProxyAuth(raw []string) error {
	prefixes, _, err := parseTrustedPrefixes(raw)
	if err != nil {
		return err
	}
	if len(prefixes) == 0 {
		return errors.New("trusted_proxies cannot be empty while Reverse Proxy SSO (proxy_auth) is active")
	}
	for _, p := range prefixes {
		if isTooBroadProxyPrefix(p) {
			if p.Addr().Is6() {
				return fmt.Errorf("trusted proxy CIDR %s is too broad for Reverse Proxy SSO (minimum /32 for IPv6)", p.String())
			}
			return fmt.Errorf("trusted proxy CIDR %s is too broad for Reverse Proxy SSO (minimum /8)", p.String())
		}
	}
	return nil
}

// proxyMarkerHeaders are request headers that only a reverse proxy, tunnel or CDN adds. A browser
// talking straight to Vibarr never sends them, so any one of them means "not a direct connection".
var proxyMarkerHeaders = []string{
	"Forwarded", "Via", "X-Real-IP", "X-Client-IP", "X-Cluster-Client-IP", "X-Original-Forwarded-For",
	"X-Original-Host", "X-ProxyUser-Ip", "X-Scheme", "True-Client-IP",
	"CF-Connecting-IP", "CF-Connecting-IPv6", "CF-Ray", "CF-Visitor", "CF-IPCountry", "CDN-Loop",
	"Fastly-Client-IP", "Fly-Client-IP", "X-Envoy-External-Address", "X-Azure-ClientIP", "X-Azure-FDID",
	"X-Amzn-Trace-Id", "Tailscale-User-Login", "Tailscale-User-Name", "Tailscale-Funnel-Request",
}

// hasForwardingHeaders detects whether any reverse-proxy or tunnel forwarding header is present
// (every X-Forwarded-* header plus the proxyMarkerHeaders list).
func hasForwardingHeaders(r *http.Request) bool {
	if r == nil {
		return false
	}
	for _, hdr := range proxyMarkerHeaders {
		if strings.TrimSpace(r.Header.Get(hdr)) != "" {
			return true
		}
	}
	for name := range r.Header {
		if strings.HasPrefix(name, "X-Forwarded") {
			return true
		}
	}
	return false
}

// isLoopbackHostHeader reports whether a Host header names this machine's own loopback interface
// (localhost or a loopback IP literal). A DNS-rebinding page or a reverse proxy presents another name.
func isLoopbackHostHeader(hostport string) bool {
	host := strings.TrimSpace(hostport)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isDirectLocalLAN returns true ONLY when the direct TCP peer is loopback or RFC1918/ULA private
// AND zero forwarding headers are present (prevents cloudflared / Tailscale Funnel / reverse proxy bypass).
// When VIBARR_LAN_CIDRS is set (comma-separated IPs or CIDRs), only peers matching that allowlist are
// treated as direct LAN (useful under rootless Podman or Kubernetes NodePort SNAT).
func isDirectLocalLAN(r *http.Request) bool {
	if r == nil || hasForwardingHeaders(r) {
		return false
	}
	// No browser speaks HTTP/1.0; it is what a forwarder that adds no headers sends by default.
	if r.ProtoMajor == 1 && r.ProtoMinor == 0 {
		return false
	}
	peer, ok := parseRemoteAddr(r.RemoteAddr)
	if !ok {
		return false
	}
	lanList := strings.TrimSpace(os.Getenv("VIBARR_LAN_CIDRS"))
	if hostIsPublicIPLiteral(r.Host, lanList) {
		return false
	}
	if raw := lanList; raw != "" {
		return peerMatchesCIDRList(peer, raw)
	}
	if peer.IsLoopback() {
		return true
	}
	return peer.IsPrivate() && !isLocalSubnetGateway(peer) && !privateSourceIsRewritten(peer)
}

// privateSourceIsRewritten reports a setup that replaces every visitor's address with a private one:
// Kubernetes node ports use a node's address, older rootless Podman uses the container's own.
func privateSourceIsRewritten(peer netip.Addr) bool {
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return true
	}
	return isOwnInterfaceAddr(peer) && insideContainer()
}

// hostIsPublicIPLiteral reports a Host header that is an IP address outside the loopback, private
// and link-local ranges and outside lanList: a visitor who typed this server's public address.
func hostIsPublicIPLiteral(hostport, lanList string) bool {
	host := strings.TrimSpace(hostport)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsUnspecified() || addr.IsPrivate() || addr.IsLinkLocalUnicast() {
		return false
	}
	return lanList == "" || !peerMatchesCIDRList(addr, lanList)
}

func peerMatchesCIDRList(peer netip.Addr, raw string) bool {
	peer = peer.Unmap()
	matchedAny := false
	for _, entry := range strings.Split(raw, ",") {
		s := strings.TrimSpace(entry)
		if s == "" {
			continue
		}
		if pfx, err := netip.ParsePrefix(s); err == nil {
			matchedAny = true
			if pfx.Contains(peer) {
				return true
			}
			continue
		}
		if addr, err := netip.ParseAddr(s); err == nil {
			matchedAny = true
			if addr.Unmap() == peer {
				return true
			}
		}
	}
	_ = matchedAny
	return false
}

// isLocalDirectHostHeader reports whether hostport names a local/LAN target rather than an
// arbitrary internet domain (defeating DNS rebinding attacks where evil.example resolves to a LAN IP).
func isLocalDirectHostHeader(hostport string) bool {
	host := strings.TrimSpace(hostport)
	if host == "" {
		return false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"), "."))
	if host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return true
	}
	if strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".lan") ||
		strings.HasSuffix(host, ".home.arpa") || strings.HasSuffix(host, ".internal") {
		return true
	}
	// Single-label local hostname (e.g. "unraid", "vibarr", Docker service name) with no dots.
	if !strings.Contains(host, ".") {
		return true
	}
	if hn, err := os.Hostname(); err == nil && strings.EqualFold(strings.TrimSpace(hn), host) {
		return true
	}
	return false
}

// isAllowedDirectHost checks r.Host against local/LAN hosts, configured TrustedOrigins,
// configured Cloudflare public host, and optional VIBARR_ALLOWED_HOSTS.
func (s *Server) isAllowedDirectHost(r *http.Request) bool {
	return r != nil && s.isAllowedDirectHostName(r.Host)
}

func (s *Server) isAllowedDirectHostName(hostport string) bool {
	if isLocalDirectHostHeader(hostport) {
		return true
	}
	host := strings.TrimSpace(hostport)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"), "."))
	if host == "" {
		return false
	}
	if s != nil && s.hosting != nil {
		for _, orig := range s.hosting.allTrustedOrigins() {
			if u, err := url.Parse(strings.TrimSpace(orig)); err == nil {
				if strings.EqualFold(u.Hostname(), host) {
					return true
				}
			}
		}
	}
	if s != nil && s.cloudflare != nil {
		if cfHost := strings.TrimSpace(s.cloudflare.config().PublicHost); cfHost != "" && strings.EqualFold(cfHost, host) {
			return true
		}
	}
	if raw := strings.TrimSpace(os.Getenv("VIBARR_ALLOWED_HOSTS")); raw != "" {
		for _, item := range strings.Split(raw, ",") {
			item = strings.ToLower(strings.TrimSpace(item))
			if h, _, err := net.SplitHostPort(item); err == nil {
				item = h
			}
			item = strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(item, "["), "]"), ".")
			if item != "" && item == host {
				return true
			}
		}
	}
	return false
}

// isDirectLocalLANRequest combines direct RFC1918/loopback peer verification with Host-header
// DNS-rebinding protection.
func (s *Server) isDirectLocalLANRequest(r *http.Request) bool {
	return isDirectLocalLAN(r) && s.isAllowedDirectHost(r) && !s.browserOnOtherSite(r)
}

// browserOnOtherSite reports a browser that says it is on an address which is not one of this
// server's own names: the mark of a reverse proxy in front that adds no headers of its own.
func (s *Server) browserOnOtherSite(r *http.Request) bool {
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
		return true
	}
	for _, name := range []string{"Origin", "Referer"} {
		raw := strings.TrimSpace(r.Header.Get(name))
		if raw == "" || raw == "null" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			continue
		}
		if !s.isAllowedDirectHostName(u.Host) {
			return true
		}
	}
	return false
}

// localInterfaceAddrs lists this machine's interface addresses; a variable so tests can stand in.
var localInterfaceAddrs = net.InterfaceAddrs

// insideContainer is a variable so tests can stand in.
var insideContainer = diagnostics.InContainer

// isLocalSubnetGateway reports whether peer is the first host of one of this machine's own
// subnets (the usual router or container bridge gateway) and not one of this machine's addresses.
// Behind a container's published port every outside visitor arrives from the bridge gateway,
// so that address cannot stand for "someone on the home network".
func isLocalSubnetGateway(peer netip.Addr) bool {
	addrs, err := localInterfaceAddrs()
	if err != nil {
		return false
	}
	gateway := false
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(ipn.IP)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		if ip == peer {
			return false
		}
		ones, _ := ipn.Mask.Size()
		pfx, err := ip.Prefix(ones)
		if err != nil || !pfx.Contains(peer) {
			continue
		}
		if pfx.Masked().Addr().Next() == peer {
			gateway = true
		}
	}
	return gateway
}

// validateProxyAuthUsername enforces strict username characters for ForwardAuth headers.
func validateProxyAuthUsername(raw string) (string, bool) {
	u := strings.TrimSpace(raw)
	if len(u) == 0 || len(u) > 64 {
		return "", false
	}
	for i := 0; i < len(u); i++ {
		c := u[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '@' || c == '-'
		if !ok {
			return "", false
		}
	}
	return u, true
}

func NormalizeBaseURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "/" {
		return "", nil
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	s = strings.TrimRight(s, "/")
	if strings.ContainsAny(s, " \t\r\n?#\\") || strings.Contains(s, "..") || strings.Contains(s, "//") {
		return "", errors.New("base_url must be a clean subpath like /vibarr")
	}
	low := strings.ToLower(s)
	if low == "/api" || strings.HasPrefix(low, "/api/") || low == "/ping" {
		return "", errors.New("base_url cannot use reserved path /api or /ping")
	}
	return s, nil
}

func parseTrustedPrefixes(raw []string) ([]netip.Prefix, []string, error) {
	prefixes := make([]netip.Prefix, 0, len(raw))
	clean := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, entry := range raw {
		s := strings.TrimSpace(entry)
		if s == "" {
			continue
		}
		var pfx netip.Prefix
		if strings.Contains(s, "/") {
			p, err := netip.ParsePrefix(s)
			if err != nil {
				return nil, nil, fmt.Errorf("invalid trusted proxy CIDR %q", s)
			}
			pfx = p.Masked()
		} else {
			addr, err := netip.ParseAddr(s)
			if err != nil {
				return nil, nil, fmt.Errorf("invalid trusted proxy IP %q", s)
			}
			addr = addr.Unmap()
			pfx = netip.PrefixFrom(addr, addr.BitLen())
		}
		norm := pfx.String()
		if !seen[norm] {
			seen[norm] = true
			prefixes = append(prefixes, pfx)
			clean = append(clean, norm)
		}
	}
	return prefixes, clean, nil
}

func validateTrustedOrigins(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, entry := range raw {
		s := strings.TrimRight(strings.TrimSpace(entry), "/")
		if s == "" {
			continue
		}
		u, err := url.Parse(s)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" || u.RawQuery != "" {
			return nil, fmt.Errorf("invalid trusted origin %q — must be scheme://host[:port] with no path (e.g. https://vibarr.example.com)", entry)
		}
		norm := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
		if !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	return out, nil
}

type hostingState struct {
	mu         sync.RWMutex
	envBaseURL string
	cfg        HostingConfig
	prefixes   []netip.Prefix
	csrf       *http.CrossOriginProtection
	edge       *cloudflareState
}

var (
	envTrustedMu     sync.Mutex
	envTrustedSet    bool
	envTrustedRaw    string
	envTrustedParsed []string
)

// parseEnvTrustedOrigins parses VIBARR_TRUSTED_ORIGINS entry-by-entry so one bad value warns without dropping valid entries.
// Results are cached by raw env string so invalid entries warn once instead of on every request.
func parseEnvTrustedOrigins(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	envTrustedMu.Lock()
	if envTrustedSet && envTrustedRaw == raw {
		cached := envTrustedParsed
		envTrustedMu.Unlock()
		return cached
	}
	envTrustedMu.Unlock()

	var out []string
	seen := map[string]bool{}
	for _, entry := range strings.Split(raw, ",") {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		valid, err := validateTrustedOrigins([]string{entry})
		if err != nil {
			slog.Warn("ignoring invalid VIBARR_TRUSTED_ORIGINS entry", "err", err)
			continue
		}
		for _, v := range valid {
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	envTrustedMu.Lock()
	envTrustedRaw = raw
	envTrustedParsed = out
	envTrustedSet = true
	envTrustedMu.Unlock()
	return out
}

func newHostingState(envBaseURL, envTrustedOrigins string) *hostingState {
	cfg := DefaultHostingConfig()
	normEnvBase := ""
	if b, err := NormalizeBaseURL(envBaseURL); err == nil {
		cfg.BaseURL = b
		normEnvBase = b
	}
	if valid := parseEnvTrustedOrigins(envTrustedOrigins); len(valid) > 0 {
		cfg.TrustedOrigins = valid
	}
	hs := &hostingState{envBaseURL: normEnvBase}
	_ = hs.apply(cfg)
	return hs
}

func (h *hostingState) apply(in HostingConfig) error {
	base, err := NormalizeBaseURL(in.BaseURL)
	if err != nil {
		return err
	}
	prefixes, cleanProxies, err := parseTrustedPrefixes(in.TrustedProxies)
	if err != nil {
		return err
	}
	cleanOrigins, err := validateTrustedOrigins(in.TrustedOrigins)
	if err != nil {
		return err
	}
	mode := strings.ToLower(strings.TrimSpace(in.CookieSecureMode))
	switch mode {
	case "", "auto":
		mode = "auto"
	case "always", "never":
	default:
		return errors.New("cookie_secure_mode must be auto, always, or never")
	}
	hdr := strings.TrimSpace(in.ProxyAuthHeader)
	if hdr == "" {
		hdr = "Remote-User"
	}
	if !allowedProxyAuthHeaders[hdr] {
		return errors.New("proxy_auth_header must be Remote-User, X-Authentik-Username, or X-Forwarded-User")
	}

	cop := http.NewCrossOriginProtection()
	// Merge env VIBARR_TRUSTED_ORIGINS + saved UI trusted origins
	allOrigins := append([]string{}, cleanOrigins...)
	if envValid := parseEnvTrustedOrigins(os.Getenv("VIBARR_TRUSTED_ORIGINS")); len(envValid) > 0 {
		allOrigins = append(allOrigins, envValid...)
	}
	for _, o := range allOrigins {
		_ = cop.AddTrustedOrigin(o)
	}

	in.BaseURL = base
	in.TrustedProxies = cleanProxies
	in.TrustedOrigins = cleanOrigins
	in.CookieSecureMode = mode
	in.ProxyAuthHeader = hdr

	h.mu.Lock()
	h.cfg = in
	h.prefixes = prefixes
	h.csrf = cop
	h.mu.Unlock()
	return nil
}

// sanitizeHostingConfigForLoad keeps valid persisted fields and falls back only invalid ones so
// a single bad entry or unknown enum does not drop base_url or valid trusted proxies/origins.
func sanitizeHostingConfigForLoad(in HostingConfig, envBaseURL string) HostingConfig {
	out := in
	if _, err := NormalizeBaseURL(out.BaseURL); err != nil {
		out.BaseURL = envBaseURL
	}
	validProxies := make([]string, 0, len(out.TrustedProxies))
	for _, entry := range out.TrustedProxies {
		if _, clean, err := parseTrustedPrefixes([]string{entry}); err == nil {
			validProxies = append(validProxies, clean...)
		}
	}
	out.TrustedProxies = validProxies

	validOrigins := make([]string, 0, len(out.TrustedOrigins))
	for _, entry := range out.TrustedOrigins {
		if clean, err := validateTrustedOrigins([]string{entry}); err == nil {
			validOrigins = append(validOrigins, clean...)
		}
	}
	out.TrustedOrigins = validOrigins

	switch strings.ToLower(strings.TrimSpace(out.CookieSecureMode)) {
	case "", "auto", "always", "never":
	default:
		out.CookieSecureMode = "auto"
	}
	if hdr := strings.TrimSpace(out.ProxyAuthHeader); hdr != "" && !allowedProxyAuthHeaders[hdr] {
		out.ProxyAuthHeader = ""
	}
	return out
}

func (h *hostingState) loadFromDB(ctx context.Context, dbm *sql.DB) {
	if dbm == nil {
		return
	}
	var raw string
	if err := dbm.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = ? AND key = ?", hostingNamespace, hostingKey).Scan(&raw); err == nil && raw != "" {
		saved := DefaultHostingConfig()
		if err := json.Unmarshal([]byte(raw), &saved); err != nil {
			slog.Warn("saved hosting config could not be parsed; keeping defaults", "err", err)
			return
		}
		// Preserve explicit VIBARR_BASE_URL when saved UI config left BaseURL blank.
		if strings.TrimSpace(saved.BaseURL) == "" && h.envBaseURL != "" {
			saved.BaseURL = h.envBaseURL
		}
		if err := h.apply(saved); err != nil {
			slog.Warn("saved hosting config had invalid fields; falling back to defaults for those fields", "err", err)
			sanitized := sanitizeHostingConfigForLoad(saved, h.envBaseURL)
			if err2 := h.apply(sanitized); err2 != nil {
				slog.Warn("saved hosting config could not be applied", "err", err2)
			}
		}
	}
}

func (h *hostingState) getConfig() HostingConfig {
	h.mu.RLock()
	defer h.mu.RUnlock()
	cp := h.cfg
	cp.TrustedProxies = append([]string{}, h.cfg.TrustedProxies...)
	cp.TrustedOrigins = append([]string{}, h.cfg.TrustedOrigins...)
	return cp
}

func (h *hostingState) getCSRF() *http.CrossOriginProtection {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.csrf
}

func (h *hostingState) isTrustedAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, p := range h.prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func parseRemoteAddr(remoteAddr string) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

// isTrustedPeer reports whether the direct TCP peer (r.RemoteAddr) is inside trusted_proxies.
func (h *hostingState) isTrustedPeer(r *http.Request) bool {
	peer, ok := parseRemoteAddr(r.RemoteAddr)
	return ok && h.isTrustedAddr(peer)
}

// clientIP resolves the real client IP safely:
// - If r.RemoteAddr is NOT in trusted_proxies, always returns r.RemoteAddr (ignores spoofed XFF!).
// - If r.RemoteAddr IS trusted, walks X-Forwarded-For from the RIGHT returning the first untrusted IP.
func (h *hostingState) clientIP(r *http.Request) netip.Addr {
	peer, ok := parseRemoteAddr(r.RemoteAddr)
	if !ok {
		return netip.Addr{}
	}
	if h.edge != nil {
		if addr, ok := h.edge.visitorAddr(r); ok {
			return addr
		}
	}
	if !h.isTrustedAddr(peer) {
		return peer
	}
	h.mu.RLock()
	trustCF := h.cfg.TrustCloudflare
	h.mu.RUnlock()

	if trustCF {
		if cfIP := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cfIP != "" {
			if addr, ok := parseRemoteAddr(cfIP); ok {
				return addr
			}
		}
	}
	// A proxy may add its own header line instead of extending the visitor's; all lines count,
	// in order, so the entry nearest to this server is always the one a trusted proxy wrote.
	if xff := strings.TrimSpace(strings.Join(r.Header.Values("X-Forwarded-For"), ",")); xff != "" {
		parts := strings.Split(xff, ",")
		var leftmost netip.Addr
		for i := len(parts) - 1; i >= 0; i-- {
			addr, ok := parseRemoteAddr(parts[i])
			if !ok {
				return peer
			}
			leftmost = addr
			if !h.isTrustedAddr(addr) {
				return addr
			}
		}
		if leftmost.IsValid() {
			return leftmost
		}
		return peer
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if addr, ok := parseRemoteAddr(xri); ok {
			return addr
		}
	}
	return peer
}

// forwardedProtoIsHTTPS checks X-Forwarded-Proto (including multi-hop lists like "https, http"),
// X-Forwarded-Ssl: on, and RFC 7239 Forwarded (proto=https). Caller must verify peer trust first.
func forwardedProtoIsHTTPS(r *http.Request) bool {
	if xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); xfp != "" {
		first := strings.TrimSpace(strings.Split(xfp, ",")[0])
		if strings.EqualFold(first, "https") {
			return true
		}
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Ssl")), "on") {
		return true
	}
	if fwd := strings.TrimSpace(r.Header.Get("Forwarded")); fwd != "" {
		firstHop := strings.Split(fwd, ",")[0]
		for _, part := range strings.Split(firstHop, ";") {
			kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
			if len(kv) == 2 && strings.EqualFold(strings.TrimSpace(kv[0]), "proto") {
				val := strings.Trim(strings.TrimSpace(kv[1]), `"`)
				if strings.EqualFold(val, "https") {
					return true
				}
			}
		}
	}
	return false
}

// shouldUseSecureCookie automatically detects HTTPS behind trusted proxies (X-Forwarded-Proto: https,
// multi-hop "https, http", X-Forwarded-Ssl: on, or RFC 7239 Forwarded: proto=https) or direct TLS,
// while respecting explicit always/never overrides and VIBARR_COOKIE_SECURE.
func (h *hostingState) shouldUseSecureCookie(r *http.Request, envForceSecure bool) bool {
	if envForceSecure {
		return true
	}
	h.mu.RLock()
	mode := h.cfg.CookieSecureMode
	h.mu.RUnlock()
	switch mode {
	case "always":
		return true
	case "never":
		return false
	default: // "auto"
		if r != nil && r.TLS != nil {
			return true
		}
		if r != nil && (h.isTrustedPeer(r) || (h.edge != nil && h.edge.vouchesForwardedProto(r))) && forwardedProtoIsHTTPS(r) {
			return true
		}
		return false
	}
}

func sanitizeSnippetDomain(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	if idx := strings.IndexAny(s, "/?# \t\r\n"); idx >= 0 {
		s = s[:idx]
	}
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < 253; i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == ':' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "vibarr.example.com"
	}
	return b.String()
}

// GenerateProxySnippet returns ready-to-paste reverse proxy configs (Nginx, Caddy, Traefik, Cloudflare Tunnel)
// with proper Host preservation, X-Forwarded-* headers, and SSE no-buffering settings.
// port is the one Vibarr listens on; 0 means the default.
func GenerateProxySnippet(kind string, cfg HostingConfig, hostDomain string, port int) (string, string) {
	if port == 0 {
		port = 9705
	}
	dom := sanitizeSnippetDomain(hostDomain)
	base := cfg.BaseURL
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "caddy":
		// route keeps the written order: the headers go first, then forward_auth can set one.
		// The subpath comes off after forward_auth, so a sign-in returns the visitor to the full address.
		if base != "" {
			return "Caddyfile", fmt.Sprintf(`%s {
    redir %s %s/ 308
    handle %s/* {
        route {
            # Remove sign-in headers a visitor sends:
            request_header -Remote-User
            request_header -X-Authentik-Username
            request_header -X-Forwarded-User
            # Using a sign-in proxy? Put its forward_auth block here, with copy_headers Remote-User.
            uri strip_prefix %s
            # Change this address if the proxy runs on another machine or the container port is remapped.
            reverse_proxy 127.0.0.1:%d {
                flush_interval -1
            }
        }
    }
}`, dom, base, base, base, base, port)
		}
		return "Caddyfile", fmt.Sprintf(`%s {
    route {
        # Remove sign-in headers a visitor sends:
        request_header -Remote-User
        request_header -X-Authentik-Username
        request_header -X-Forwarded-User
        # Using a sign-in proxy? Put its forward_auth block here, with copy_headers Remote-User.
        # Change this address if the proxy runs on another machine or the container port is remapped.
        reverse_proxy 127.0.0.1:%d {
            flush_interval -1
        }
    }
}`, dom, port)

	case "traefik":
		rule := fmt.Sprintf("Host(`%s`)", dom)
		if base != "" {
			rule = fmt.Sprintf("Host(`%s`) && PathPrefix(`%s`)", dom, base)
		}
		return "traefik-vibarr.yml", fmt.Sprintf(`http:
  routers:
    vibarr:
      rule: "%s"
      entryPoints: ["websecure"]
      tls: {}
      # Using a sign-in proxy? Add its middleware after this one.
      middlewares: ["vibarr-strip-sign-in"]
      service: vibarr
  middlewares:
    # Removes sign-in headers a visitor sends:
    vibarr-strip-sign-in:
      headers:
        customRequestHeaders:
          Remote-User: ""
          X-Authentik-Username: ""
          X-Forwarded-User: ""
  services:
    vibarr:
      loadBalancer:
        responseForwarding:
          flushInterval: "-1"
        servers:
          # Change this address if the proxy runs on another machine or the container port is remapped.
          - url: "http://vibarr:%d"`, rule, port)

	case "cloudflare":
		return "cloudflared-config.yml", fmt.Sprintf(`tunnel: <YOUR_TUNNEL_UUID>
credentials-file: /etc/cloudflared/<YOUR_TUNNEL_UUID>.json

# Keep Reverse Proxy SSO off in Vibarr with this setup: a tunnel on its own passes on
# sign-in headers a visitor sends. Put a sign-in proxy in between if you need SSO.
ingress:
  - hostname: %s
    # Change this address if the proxy runs on another machine or the container port is remapped.
    service: http://127.0.0.1:%d
    originRequest:
      noHappyEyeballs: true
      httpHostHeader: %s
  - service: http_status:404`, dom, port, dom)

	default: // nginx
		loc := "/"
		exactRedir := ""
		if base != "" {
			loc = base + "/"
			exactRedir = fmt.Sprintf("    location = %s {\n        return 308 %s/;\n    }\n\n", base, base)
		}
		certHost := dom
		if h, _, err := net.SplitHostPort(dom); err == nil && h != "" {
			certHost = h
		}
		return "nginx-vibarr.conf", fmt.Sprintf(`map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    listen 443 ssl http2;
    server_name %s;

    # Point these two lines at your own certificate files:
    ssl_certificate     /etc/letsencrypt/live/%s/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/%s/privkey.pem;

%s    location %s {
        # Change this address if the proxy runs on another machine or the container port is remapped.
        proxy_pass http://127.0.0.1:%d/;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;

        # Required for the Desktop browser's live connection:
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;

        # Strip client-supplied auth headers (replace with $remote_user if using Authelia/Authentik):
        proxy_set_header Remote-User "";
        proxy_set_header X-Authentik-Username "";
        proxy_set_header X-Forwarded-User "";

        # Lets backups and other large files upload (nginx stops at 1 MB otherwise):
        client_max_body_size 0;
        proxy_request_buffering off;

        # Required for Vibarr live SSE events & live logs streaming:
        proxy_buffering off;
        proxy_cache off;
        proxy_read_timeout 1h;
        chunked_transfer_encoding on;
    }
}`, dom, certHost, certHost, exactRedir, loc, port)
	}
}

// untrustedProxy reports a request that carries proxy headers from a sender outside
// trusted_proxies. The sender's address is returned only when it is loopback or private:
// a proxy the owner runs, and the only kind worth offering to trust.
func (h *hostingState) untrustedProxy(r *http.Request) (bool, string) {
	if !hasForwardingHeaders(r) || h.isTrustedPeer(r) {
		return false, ""
	}
	if h.edge != nil {
		if _, ok := h.edge.visitorAddr(r); ok {
			return false, ""
		}
	}
	peer, ok := parseRemoteAddr(r.RemoteAddr)
	if !ok {
		return false, ""
	}
	if peer.IsLoopback() || peer.IsPrivate() {
		return true, peer.String()
	}
	return true, ""
}

func (s *Server) hostingReply(r *http.Request, cfg HostingConfig) map[string]any {
	untrusted, proxyPeer := s.hosting.untrustedProxy(r)
	return map[string]any{
		"config":          cfg,
		"detected_ip":     s.hosting.clientIP(r).String(),
		"trusted_peer":    s.hosting.isTrustedPeer(r),
		"detected_https":  s.hosting.shouldUseSecureCookie(r, s.cfg.CookieSecure),
		"untrusted_proxy": untrusted,
		"proxy_peer":      proxyPeer,
	}
}

func (s *Server) handleGetHosting(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.hostingReply(r, s.hosting.getConfig()))
}

func (s *Server) handlePatchHosting(w http.ResponseWriter, r *http.Request) {
	if caller, ok := auth.UserFromContext(r.Context()); !ok || caller == nil || caller.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Updating reverse proxy and trusted hosting settings requires an interactive owner password session")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	// Start from the saved config so a field the request does not name keeps its value.
	in := s.hosting.getConfig()
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if s.getAuthMode() == "proxy_auth" {
		if err := validateProxiesForProxyAuth(in.TrustedProxies); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	prev := s.hosting.getConfig()
	if err := s.hosting.apply(in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	saved := s.hosting.getConfig()
	raw, _ := json.Marshal(saved)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		_, e := tx.ExecContext(
			r.Context(),
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			hostingNamespace, hostingKey, string(raw), now,
		)
		return e
	}); err != nil {
		_ = s.hosting.apply(prev)
		writeError(w, http.StatusInternalServerError, "failed to save hosting config")
		return
	}
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{"namespace": "hosting"}, "settings", "hosting")
	writeJSON(w, http.StatusOK, s.hostingReply(r, saved))
}

func (s *Server) handleHostingSnippet(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		Proxy  string `json:"proxy"`
		Domain string `json:"domain"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	filename, content := GenerateProxySnippet(body.Proxy, s.hosting.getConfig(), body.Domain, s.cfg.Port)
	writeJSON(w, http.StatusOK, map[string]any{
		"proxy":    strings.ToLower(strings.TrimSpace(body.Proxy)),
		"filename": filename,
		"content":  content,
	})
}

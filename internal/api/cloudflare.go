package api

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

// Optional Cloudflare protection. Nothing here is active until the owner turns it on:
//   - a guided setup that pre-fills what to paste into the Cloudflare dashboard,
//   - "require sign-in token": requests that are not straight from the local network must carry a
//     valid Cloudflare Access token (verified in cloudflare_access.go),
//   - "only through Cloudflare": for a reverse proxy or forwarded port behind Cloudflare's proxy,
//     requests must arrive from Cloudflare's published address ranges,
//   - optional sign-in with the verified e-mail in the token, mapped by the owner to an account.
//
// Vibarr's own session and API-key checks always run after these gates, never instead of them.
const (
	cloudflareSettingsKey       = "cloudflare"
	cloudflareRangesSettingsKey = "cloudflare_ranges"
	cloudflareUndoSettingsKey   = "cloudflare_undo"
	cloudflareDisableEnv        = "VIBARR_DISABLE_CLOUDFLARE"

	cfSetupTunnelDocker = "tunnel_docker"
	cfSetupTunnelHost   = "tunnel_host"
	cfSetupProxied      = "proxied"
	cfSetupNone         = "none"

	cloudflareMaxIdentities = 100
)

// CloudflareIdentity maps one verified sign-in e-mail to one existing account.
type CloudflareIdentity struct {
	Email    string `json:"email"`
	UserID   int64  `json:"user_id"`
	Username string `json:"username"`
}

// CloudflareConfig is the saved state of the Cloudflare protection. The team name and audience
// tag are identifiers shown in the Cloudflare dashboard, not secrets; no tunnel token, password
// or API token is ever stored.
type CloudflareConfig struct {
	Setup              string               `json:"setup"`
	PublicHost         string               `json:"public_host"`
	TeamName           string               `json:"team_name"`
	Audience           string               `json:"audience"`
	RequireAccessToken bool                 `json:"require_access_token"`
	AllowAPIKeys       bool                 `json:"allow_api_keys"`
	OnlyViaCloudflare  bool                 `json:"only_via_cloudflare"`
	IdentityLogin      bool                 `json:"identity_login"`
	IdentityMap        []CloudflareIdentity `json:"identity_map"`
}

func (c CloudflareConfig) clone() CloudflareConfig {
	c.IdentityMap = append([]CloudflareIdentity{}, c.IdentityMap...)
	return c
}

func (c CloudflareConfig) accessConfigured() bool { return c.TeamName != "" && c.Audience != "" }

type cloudflareState struct {
	hosting  *hostingState
	disabled bool

	// Seams replaced by tests; production values are fixed in newCloudflareState.
	client      *http.Client
	certsBase   string
	rangesV4URL string
	rangesV6URL string
	probeURL    func(host, basePath string) string
	ifaceAddrs  func() ([]net.Addr, error)
	now         func() time.Time
	outbound    func(host, purpose string)

	mu        sync.RWMutex
	cfg       CloudflareConfig
	ranges    cloudflareRanges
	verifier  *accessVerifier
	rejectLog map[string]time.Time
}

func cloudflareDisabledByEnv() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(cloudflareDisableEnv)))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func newCloudflareState(hs *hostingState) *cloudflareState {
	c := &cloudflareState{
		hosting:     hs,
		disabled:    cloudflareDisabledByEnv(),
		client:      newCloudflareHTTPClient(),
		rangesV4URL: cloudflareRangesV4URL,
		rangesV6URL: cloudflareRangesV6URL,
		probeURL:    func(host, basePath string) string { return "https://" + host + basePath + "/api/v1/health" },
		ifaceAddrs:  net.InterfaceAddrs,
		now:         time.Now,
		outbound:    func(string, string) {},
		ranges:      builtinCloudflareRanges(),
		rejectLog:   map[string]time.Time{},
	}
	if hs != nil {
		hs.edge = c
	}
	if c.disabled {
		slog.Warn("cloudflare requirements are switched off for this run", "env", cloudflareDisableEnv)
	}
	return c
}

var errNonPublicDial = errors.New("refusing to connect to a non-public address")

// checkPublicDialAddress only lets the Cloudflare lookups (signing keys, address ranges, the
// public-address test) connect to public internet addresses, after DNS resolution.
func checkPublicDialAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("invalid dial address %q", host)
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() || carrierGradeNAT.Contains(addr) {
		return fmt.Errorf("%w %s", errNonPublicDial, addr)
	}
	return nil
}

func newCloudflareHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout: 5 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			return checkPublicDialAddress(address)
		},
	}
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			Proxy:                  nil,
			DialContext:            dialer.DialContext,
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:    5 * time.Second,
			ResponseHeaderTimeout:  6 * time.Second,
			MaxResponseHeaderBytes: 16 << 10,
			MaxIdleConns:           2,
			IdleConnTimeout:        30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (c *cloudflareState) config() CloudflareConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cfg.clone()
}

func (c *cloudflareState) snapshot() (CloudflareConfig, *accessVerifier, cloudflareRanges) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cfg, c.verifier, c.ranges
}

func (c *cloudflareState) newVerifier(team, audience string) *accessVerifier {
	v := newAccessVerifier(team, audience, c.client, c.certsBase)
	v.now = c.now
	v.onFetch = func() { c.outbound(team+accessTeamDomain, "Cloudflare sign-in signing keys") }
	return v
}

// setConfig installs an already validated configuration, keeping the signing-key cache when the
// team and application did not change.
func (c *cloudflareState) setConfig(cfg CloudflareConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case !cfg.accessConfigured():
		c.verifier = nil
	case c.verifier == nil || c.verifier.team != cfg.TeamName || c.verifier.audience != cfg.Audience:
		c.verifier = c.newVerifier(cfg.TeamName, cfg.Audience)
	}
	c.cfg = cfg.clone()
}

func (c *cloudflareState) setRanges(r cloudflareRanges) {
	c.mu.Lock()
	c.ranges = r
	c.mu.Unlock()
}

func (c *cloudflareState) reset() {
	c.setConfig(CloudflareConfig{})
	c.setRanges(builtinCloudflareRanges())
}

func readSetting(ctx context.Context, dbm *sql.DB, key string, into any) bool {
	var raw string
	err := dbm.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = ? AND key = ?", hostingNamespace, key).Scan(&raw)
	return err == nil && raw != "" && json.Unmarshal([]byte(raw), into) == nil
}

// sanitizeCloudflareConfigForLoad preserves protection settings fail-closed when a persisted row
// fails strict validation (for example an unknown future setup mode or an invalid identity rule).
func sanitizeCloudflareConfigForLoad(in CloudflareConfig) CloudflareConfig {
	out := CloudflareConfig{
		RequireAccessToken: in.RequireAccessToken,
		AllowAPIKeys:       in.AllowAPIKeys,
		OnlyViaCloudflare:  in.OnlyViaCloudflare,
		IdentityLogin:      in.IdentityLogin,
	}
	switch in.Setup {
	case "", cfSetupTunnelDocker, cfSetupTunnelHost, cfSetupProxied, cfSetupNone:
		out.Setup = in.Setup
	default:
		// Unknown setup value: use the most restrictive known mode so OnlyViaCloudflare stays active.
		out.Setup = cfSetupProxied
	}
	if out.Setup != cfSetupProxied && out.OnlyViaCloudflare {
		out.Setup = cfSetupProxied
	}
	if host, err := normalizePublicHost(in.PublicHost); err == nil {
		out.PublicHost = host
	}
	team, teamErr := normalizeTeamName(in.TeamName)
	aud, audErr := normalizeAudience(in.Audience)
	if teamErr == nil && audErr == nil && team != "" && aud != "" {
		out.TeamName = team
		out.Audience = aud
	}
	if !out.accessConfigured() {
		out.IdentityLogin = false
	}
	seen := map[string]bool{}
	for _, m := range in.IdentityMap {
		if len(out.IdentityMap) >= cloudflareMaxIdentities {
			break
		}
		email, ok := canonicalIdentityEmail(strings.TrimSpace(m.Email))
		if !ok || seen[email] || m.UserID <= 0 {
			continue
		}
		seen[email] = true
		m.Email = email
		out.IdentityMap = append(out.IdentityMap, m)
	}
	return out
}

// loadFromDB restores the saved configuration. If a stored row fails strict validation, protection
// flags and valid fields are preserved fail-closed rather than silently turning protection off.
func (c *cloudflareState) loadFromDB(ctx context.Context, dbm *sql.DB) {
	if dbm == nil {
		return
	}
	var cfg CloudflareConfig
	if readSetting(ctx, dbm, cloudflareSettingsKey, &cfg) {
		if clean, err := normalizeCloudflareConfig(cfg); err == nil {
			c.setConfig(clean)
		} else {
			slog.Warn("saved cloudflare settings failed strict validation; keeping protection active with sanitized settings", "err", err)
			c.setConfig(sanitizeCloudflareConfigForLoad(cfg))
		}
	}
	var ranges cloudflareRanges
	if readSetting(ctx, dbm, cloudflareRangesSettingsKey, &ranges) && ranges.usable() {
		c.setRanges(ranges)
	}
}

// normalizePublicHost accepts a host name or a pasted URL and returns the bare lower-case host.
func normalizePublicHost(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", nil
	}
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSuffix(s, ".")
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	if len(s) > 253 || !strings.Contains(s, ".") {
		return "", errors.New("enter the full address, for example vibarr.example.com")
	}
	if _, err := netip.ParseAddr(s); err == nil {
		return "", errors.New("enter a name such as vibarr.example.com, not a number address")
	}
	labels := strings.Split(s, ".")
	for _, label := range labels {
		if !accessTeamRe.MatchString(label) {
			return "", errors.New("the address may only contain letters, digits, dashes and dots, for example vibarr.example.com")
		}
	}
	if last := labels[len(labels)-1]; strings.Trim(last, "0123456789") == "" {
		return "", errors.New("enter a name such as vibarr.example.com, not a number address")
	}
	return s, nil
}

// canonicalIdentityEmail lower-cases ASCII letters and refuses anything outside printable ASCII,
// so look-alike Unicode letters can never match a mapped address. Plus-addressing and dots are
// kept exactly as written.
func canonicalIdentityEmail(raw string) (string, bool) {
	if len(raw) < 3 || len(raw) > 254 {
		return "", false
	}
	b := []byte(raw)
	at := 0
	for i, ch := range b {
		switch {
		case ch <= 0x20 || ch >= 0x7f:
			return "", false
		case ch == '@':
			at++
		case ch >= 'A' && ch <= 'Z':
			b[i] = ch + ('a' - 'A')
		}
	}
	if at != 1 || b[0] == '@' || b[len(b)-1] == '@' {
		return "", false
	}
	return string(b), true
}

// normalizeCloudflareConfig validates every field and returns the canonical form. It does not
// look at the database; account references are checked by the caller that saves the mapping.
func normalizeCloudflareConfig(in CloudflareConfig) (CloudflareConfig, error) {
	out := in.clone()
	switch out.Setup {
	case "", cfSetupTunnelDocker, cfSetupTunnelHost, cfSetupProxied, cfSetupNone:
	default:
		return out, errors.New("unknown setup choice")
	}
	host, err := normalizePublicHost(out.PublicHost)
	if err != nil {
		return out, err
	}
	out.PublicHost = host

	if strings.TrimSpace(out.TeamName) == "" && strings.TrimSpace(out.Audience) == "" {
		out.TeamName, out.Audience = "", ""
	} else {
		if out.TeamName, err = normalizeTeamName(out.TeamName); err != nil {
			return out, err
		}
		if out.Audience, err = normalizeAudience(out.Audience); err != nil {
			return out, err
		}
	}
	if !out.accessConfigured() && (out.RequireAccessToken || out.IdentityLogin) {
		return out, errors.New("enter the team name and the audience tag before turning on the sign-in options")
	}
	if out.Setup != cfSetupProxied {
		out.OnlyViaCloudflare = false
	}
	if len(out.IdentityMap) > cloudflareMaxIdentities {
		return out, fmt.Errorf("at most %d sign-in addresses can be mapped", cloudflareMaxIdentities)
	}
	seen := map[string]bool{}
	for i, m := range out.IdentityMap {
		email, ok := canonicalIdentityEmail(strings.TrimSpace(m.Email))
		if !ok {
			return out, fmt.Errorf("%q is not a plain e-mail address", m.Email)
		}
		if seen[email] {
			return out, fmt.Errorf("%s is listed twice", email)
		}
		if m.UserID <= 0 {
			return out, fmt.Errorf("choose an account for %s", email)
		}
		seen[email] = true
		out.IdentityMap[i].Email = email
	}
	return out, nil
}

// cloudflareView is everything the gates and the setup check need to know about how one
// request reached Vibarr. Only the TCP peer is taken at face value; headers count only when the
// peer (or the hop in front of a trusted proxy) is one that is allowed to set them.
type cloudflareView struct {
	peer           netip.Addr
	peerTrusted    bool
	peerIsEdge     bool
	hop            netip.Addr
	hopIsEdge      bool
	directLocal    bool
	forwarded      bool
	hasEdgeHeaders bool
}

// nearestUntrustedHop returns the address that connected to the outermost trusted proxy: the
// peer itself when it is not a trusted proxy, otherwise the right-most X-Forwarded-For entry
// that is not a trusted proxy. Entries further left are client-supplied and never consulted.
func (c *cloudflareState) nearestUntrustedHop(r *http.Request, peer netip.Addr) netip.Addr {
	if !c.hosting.isTrustedAddr(peer) {
		return peer
	}
	parts := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		if strings.TrimSpace(parts[i]) == "" {
			continue
		}
		addr, ok := parseRemoteAddr(parts[i])
		if !ok {
			return netip.Addr{}
		}
		if !c.hosting.isTrustedAddr(addr) {
			return addr
		}
	}
	return netip.Addr{}
}

func (c *cloudflareState) view(r *http.Request, ranges cloudflareRanges) cloudflareView {
	v := cloudflareView{
		directLocal:    isDirectLocalLAN(r),
		forwarded:      hasForwardingHeaders(r),
		hasEdgeHeaders: strings.TrimSpace(r.Header.Get("CF-Ray")) != "" && strings.TrimSpace(r.Header.Get("CF-Connecting-IP")) != "",
	}
	peer, ok := parseRemoteAddr(r.RemoteAddr)
	if !ok {
		return v
	}
	v.peer = peer
	v.peerTrusted = c.hosting.isTrustedAddr(peer)
	v.peerIsEdge = ranges.contains(peer)
	v.hop = c.nearestUntrustedHop(r, peer)
	v.hopIsEdge = ranges.contains(v.hop)
	return v
}

// arrivedThroughCloudflare decides whether a request came in over the configured Cloudflare path.
// Behind Cloudflare's proxy that is proven by the published address ranges; with a tunnel it is
// the trusted tunnel peer carrying Cloudflare's headers.
func arrivedThroughCloudflare(cfg CloudflareConfig, v cloudflareView) bool {
	if cfg.Setup == cfSetupProxied {
		return v.hopIsEdge
	}
	return v.peerTrusted && v.hasEdgeHeaders
}

func singleHeader(r *http.Request, name string) string {
	vals := r.Header.Values(name)
	if len(vals) != 1 {
		return ""
	}
	return strings.TrimSpace(vals[0])
}

// visitorAddr is consulted by hostingState.clientIP. Behind Cloudflare's proxy it returns the
// visitor address from CF-Connecting-IP only when the hop in front of the trusted proxies is
// inside Cloudflare's ranges; a request that reached the proxy any other way is attributed to
// that hop, whatever headers it carries.
func (c *cloudflareState) visitorAddr(r *http.Request) (netip.Addr, bool) {
	cfg, _, ranges := c.snapshot()
	if cfg.Setup != cfSetupProxied {
		return netip.Addr{}, false
	}
	v := c.view(r, ranges)
	if !v.hop.IsValid() || (!v.peerTrusted && !v.hopIsEdge) {
		return netip.Addr{}, false
	}
	if v.hopIsEdge {
		if addr, ok := parseRemoteAddr(singleHeader(r, "CF-Connecting-IP")); ok {
			return addr, true
		}
	}
	return v.hop, true
}

// vouchesForwardedProto lets X-Forwarded-Proto count when Cloudflare's edge connects straight
// to Vibarr (a forwarded port), where the peer is an edge address rather than a trusted proxy.
func (c *cloudflareState) vouchesForwardedProto(r *http.Request) bool {
	cfg, _, ranges := c.snapshot()
	if cfg.Setup != cfSetupProxied {
		return false
	}
	peer, ok := parseRemoteAddr(r.RemoteAddr)
	return ok && ranges.contains(peer)
}

// isSameMachineRequest is true only for a browser on the machine Vibarr runs on, talking to
// the loopback listener by a loopback name with no proxy in between.
func isSameMachineRequest(r *http.Request) bool {
	peer, ok := parseRemoteAddr(r.RemoteAddr)
	return ok && peer.IsLoopback() && !hasForwardingHeaders(r) && isLoopbackHostHeader(r.Host)
}

// admit applies the two optional gates. It returns "" to let the request continue to Vibarr's
// normal session and API-key checks, or a short reason code when the request is refused.
//
// A request straight from the local network (private peer, no proxy headers) is never gated:
// it did not come through Cloudflare, and the existing local rules decide what it may do.
// A valid token is accepted from any peer: the signature and audience are what prove the
// visitor passed the sign-in for this application, and passing the gate grants nothing by
// itself. Signing in by token identity is stricter and also requires the Cloudflare path.
func (c *cloudflareState) admit(r *http.Request, validAPIKey func(*http.Request) bool) string {
	cfg, verifier, ranges := c.snapshot()
	if c.disabled || (!cfg.RequireAccessToken && !cfg.OnlyViaCloudflare) {
		return ""
	}
	v := c.view(r, ranges)
	if v.directLocal || isHealthProbe(r, v) {
		return ""
	}
	if cfg.OnlyViaCloudflare && !v.hopIsEdge {
		return "not_through_cloudflare"
	}
	if cfg.RequireAccessToken {
		if verifier == nil {
			return "token_keys_unavailable"
		}
		if _, err := verifier.verify(r.Context(), singleHeader(r, accessTokenHeader)); err != nil {
			if cfg.AllowAPIKeys && strings.HasPrefix(r.URL.Path, "/api/") && validAPIKey != nil && validAPIKey(r) {
				return ""
			}
			return "token_" + accessErrorCode(err)
		}
	}
	return ""
}

// isHealthProbe lets a container platform keep checking that Vibarr is alive: it asks from a
// private address, straight, and only for the two pages that say nothing but "running".
func isHealthProbe(r *http.Request, v cloudflareView) bool {
	return r.Method == http.MethodGet && !v.forwarded && v.peer.IsPrivate() &&
		(r.URL.Path == "/ping" || r.URL.Path == "/api/v1/health")
}

// noteRejected writes one pass/fail style line per reason at most once a minute.
func (c *cloudflareState) noteRejected(reason string) {
	c.warnOncePerMinute("cloudflare gate refused a request", reason)
}

func (c *cloudflareState) warnOncePerMinute(msg, reason string) {
	now := c.now()
	c.mu.Lock()
	last, seen := c.rejectLog[reason]
	if seen && now.Sub(last) < time.Minute {
		c.mu.Unlock()
		return
	}
	c.rejectLog[reason] = now
	c.mu.Unlock()
	slog.Warn(msg, "reason", reason)
}

const cloudflareBlockedPage = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Vibarr</title><style>body{margin:0;min-height:100vh;display:grid;place-items:center;background:#07101d;color:#dfe8f5;font:16px/1.5 system-ui,sans-serif}main{max-width:30rem;padding:1.5rem}h1{font-size:1.2rem}p{color:#9cb2d0}</style></head><body><main><h1>This Vibarr only accepts visitors who come through its Cloudflare protection.</h1><p>Open the public address you were given and sign in there. At home, use the local address instead.</p></main></body></html>`

// guard is called for every request before routing. It answers refused requests itself and
// reports whether the request may continue.
func (s *Server) cloudflareGuard(w http.ResponseWriter, r *http.Request) bool {
	c := s.cloudflare
	if c == nil {
		return true
	}
	maintBlocked := false
	recoveryBlocked := false
	reason := c.admit(r, func(req *http.Request) bool {
		key := auth.APIKeyFromRequest(req)
		if key == "" {
			return false
		}
		if s.maint.RecoveryLocked() {
			recoveryBlocked = true
			return false
		}
		doneOp, ok := s.maint.TryBeginOp()
		if !ok {
			maintBlocked = true
			return false
		}
		defer doneOp()
		_, err := s.auth.VerifyAPIKey(req.Context(), key)
		return err == nil
	})
	if recoveryBlocked || maintBlocked {
		w.Header().Set("Retry-After", maintenanceRetryAfter)
		if recoveryBlocked {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"detail": recoveryRejectedDetail,
				"code":   "recovery_required",
			})
		} else {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"detail": maintenanceRejectedDetail,
				"code":   "maintenance",
			})
		}
		return false
	}
	if reason == "" {
		return true
	}
	c.noteRejected(reason)
	w.Header().Set("Cache-Control", "no-store")
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"detail": "This Vibarr only accepts requests that come through its Cloudflare protection.",
			"code":   "cloudflare_required",
		})
		return false
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(cloudflareBlockedPage))
	return false
}

// cloudflareIdentity signs a visitor in from the verified e-mail in their Cloudflare token when
// the owner mapped that address to an account. It is stricter than header-based proxy sign-in:
// the identity comes from the signed token, the request must have arrived over the Cloudflare
// path, unknown addresses get nothing, and no account is ever created.
func (s *Server) cloudflareIdentity(r *http.Request) *auth.User {
	c := s.cloudflare
	if c == nil || c.disabled {
		return nil
	}
	cfg, verifier, ranges := c.snapshot()
	if !cfg.IdentityLogin || verifier == nil || len(cfg.IdentityMap) == 0 {
		return nil
	}
	if !arrivedThroughCloudflare(cfg, c.view(r, ranges)) {
		return nil
	}
	claims, err := verifier.verify(r.Context(), singleHeader(r, accessTokenHeader))
	if err != nil {
		return nil
	}
	email, ok := canonicalIdentityEmail(claims.Email)
	if !ok {
		return nil
	}
	for _, m := range cfg.IdentityMap {
		if m.Email != email {
			continue
		}
		u, err := s.auth.LookupActiveUserByUsername(r.Context(), m.Username)
		if err != nil || u.ID != m.UserID {
			return nil
		}
		// Only in login mode: the other modes would go on to sign the member in another way, in
		// no_auth even as the owner.
		if u.Role != "owner" && s.getAuthMode() == "login" && s.isLockdownEnabled(r.Context()) {
			return nil
		}
		u.AuthMethod = "cloudflare_access"
		return u
	}
	return nil
}

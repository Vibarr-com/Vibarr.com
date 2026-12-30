package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

const (
	cloudflareTokenPlaceholder = "PASTE_YOUR_TUNNEL_TOKEN_HERE"
	cloudflareRangesStaleDays  = 180
)

func (s *Server) registerCloudflareRoutes() {
	s.cloudflare = newCloudflareState(s.hosting)
	s.cloudflare.outbound = func(host, purpose string) {
		_ = s.movies.RecordOutboundHost(context.Background(), host, purpose)
	}
	s.cloudflare.loadFromDB(context.Background(), s.db.Main)
	s.handleOwner("GET /api/v1/system/cloudflare", s.handleGetCloudflare)
	s.handleOwner("PATCH /api/v1/system/cloudflare", s.handlePatchCloudflare)
	s.handleOwner("POST /api/v1/system/cloudflare/check", s.handleCloudflareCheck)
	s.handleOwner("POST /api/v1/system/cloudflare/probe", s.handleCloudflareProbe)
	s.handleOwner("POST /api/v1/system/cloudflare/apply", s.handleCloudflareApply)
	s.handleOwner("POST /api/v1/system/cloudflare/undo", s.handleCloudflareUndo)
	s.handleOwner("POST /api/v1/system/cloudflare/ranges/refresh", s.handleCloudflareRangesRefresh)
}

func (s *Server) saveHostingSetting(ctx context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			hostingNamespace, key, string(raw), now)
		return e
	})
}

type hostingSettingRow struct {
	key   string
	value any
}

// saveHostingSettings stores several hosting settings together: all of them or none.
func (s *Server) saveHostingSettings(ctx context.Context, rows ...hostingSettingRow) error {
	encoded := make([]string, len(rows))
	for i, row := range rows {
		raw, err := json.Marshal(row.value)
		if err != nil {
			return err
		}
		encoded[i] = string(raw)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		for i, row := range rows {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)
				 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
				hostingNamespace, row.key, encoded[i], now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Server) deleteHostingSetting(ctx context.Context, key string) error {
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "DELETE FROM settings WHERE namespace = ? AND key = ?", hostingNamespace, key)
		return e
	})
}

// cloudflareGuide holds every value the setup steps can pre-fill from what Vibarr knows about
// itself. The compose block carries a placeholder where the tunnel token goes: Vibarr never
// asks for, sees or stores that token.
type cloudflareGuide struct {
	InContainer      bool   `json:"in_container"`
	Port             int    `json:"port"`
	BasePath         string `json:"base_path"`
	LoopbackOnly     bool   `json:"loopback_only"`
	ServiceDocker    string `json:"service_docker"`
	ServiceLocal     string `json:"service_local"`
	ServiceLAN       string `json:"service_lan"`
	Suggested        string `json:"suggested"`
	TunnelName       string `json:"tunnel_name"`
	Compose          string `json:"compose"`
	TokenPlaceholder string `json:"token_placeholder"`
}

var containerIDHostnameRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

func runningInContainer() bool {
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}

func (c *cloudflareState) firstLANAddress() string {
	addrs, err := c.ifaceAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		addr, ok := netip.AddrFromSlice(ipnet.IP)
		if !ok {
			continue
		}
		if addr = addr.Unmap(); addr.Is4() && addr.IsPrivate() {
			return addr.String()
		}
	}
	return ""
}

// localNetworkOf returns the private network of one of this machine's own interfaces that
// contains addr, when that network is no larger than a /16 (or /48 for IPv6).
func (c *cloudflareState) localNetworkOf(addr netip.Addr) (netip.Prefix, bool) {
	addrs, err := c.ifaceAddrs()
	if err != nil || !addr.IsPrivate() {
		return netip.Prefix{}, false
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		own, ok := netip.AddrFromSlice(ipnet.IP)
		if !ok {
			continue
		}
		own = own.Unmap()
		ones, _ := ipnet.Mask.Size()
		if own.Is4() {
			ones -= 8 * (len(ipnet.Mask) - 4)
		}
		minBits := 16
		if own.Is6() {
			minBits = 48
		}
		if own.Is4() != addr.Is4() || ones < minBits || ones >= own.BitLen() {
			continue
		}
		pfx := netip.PrefixFrom(own, ones).Masked()
		if pfx.Contains(addr) && own.IsPrivate() {
			return pfx, true
		}
	}
	return netip.Prefix{}, false
}

func (s *Server) listensOnLoopbackOnly() bool {
	if strings.EqualFold(s.cfg.Host, "localhost") {
		return true
	}
	ip := net.ParseIP(s.cfg.Host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) cloudflareGuideValues() cloudflareGuide {
	port := s.cfg.Port
	g := cloudflareGuide{
		InContainer:      runningInContainer(),
		Port:             port,
		BasePath:         s.hosting.getConfig().BaseURL,
		TunnelName:       "vibarr",
		TokenPlaceholder: cloudflareTokenPlaceholder,
		ServiceLocal:     "http://localhost:" + strconv.Itoa(port),
	}
	g.LoopbackOnly = s.listensOnLoopbackOnly()
	name := "vibarr"
	if h, err := os.Hostname(); err == nil && g.InContainer && accessTeamRe.MatchString(strings.ToLower(h)) && !containerIDHostnameRe.MatchString(h) {
		name = strings.ToLower(h)
	}
	g.ServiceDocker = "http://" + name + ":" + strconv.Itoa(port)
	if !g.InContainer && !g.LoopbackOnly {
		if lan := s.cloudflare.firstLANAddress(); lan != "" {
			g.ServiceLAN = "http://" + lan + ":" + strconv.Itoa(port)
		}
	}
	g.Suggested = cfSetupTunnelHost
	if g.InContainer {
		g.Suggested = cfSetupTunnelDocker
	}
	g.Compose = strings.Join([]string{
		"  cloudflared:",
		"    image: cloudflare/cloudflared:latest",
		"    container_name: cloudflared",
		"    restart: unless-stopped",
		"    command: tunnel --no-autoupdate run",
		"    environment:",
		"      - TUNNEL_TOKEN=" + cloudflareTokenPlaceholder,
	}, "\n")
	return g
}

func rangesAgeDays(r cloudflareRanges, now time.Time) int {
	t, err := time.Parse("2006-01-02", r.Updated)
	if err != nil {
		return 0
	}
	return int(now.Sub(t).Hours() / 24)
}

func (s *Server) cloudflareStatus(ctx context.Context) map[string]any {
	c := s.cloudflare
	cfg, _, ranges := c.snapshot()
	cfg = cfg.clone()
	users := []map[string]any{}
	if list, err := s.auth.ListUsers(ctx); err == nil {
		for _, u := range list {
			users = append(users, map[string]any{"id": u.ID, "username": u.Username, "role": u.Role, "disabled": u.Disabled})
		}
	}
	var undo cloudflareUndo
	return map[string]any{
		"config":          cfg,
		"disabled_by_env": c.disabled,
		"disable_env":     cloudflareDisableEnv,
		"ranges": map[string]any{
			"updated":  ranges.Updated,
			"source":   ranges.Source,
			"v4_count": len(ranges.V4),
			"v6_count": len(ranges.V6),
			"age_days": rangesAgeDays(ranges, c.now()),
		},
		"guide":          s.cloudflareGuideValues(),
		"undo_available": readSetting(ctx, s.db.Main, cloudflareUndoSettingsKey, &undo),
		"users":          users,
	}
}

func (s *Server) handleGetCloudflare(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.cloudflareStatus(r.Context()))
}

type cloudflarePatch struct {
	Setup              *string               `json:"setup"`
	PublicHost         *string               `json:"public_host"`
	TeamName           *string               `json:"team_name"`
	Audience           *string               `json:"audience"`
	RequireAccessToken *bool                 `json:"require_access_token"`
	AllowAPIKeys       *bool                 `json:"allow_api_keys"`
	OnlyViaCloudflare  *bool                 `json:"only_via_cloudflare"`
	IdentityLogin      *bool                 `json:"identity_login"`
	IdentityMap        *[]CloudflareIdentity `json:"identity_map"`
}

// resolveIdentityAccounts replaces the client-supplied account names with the stored ones and
// refuses references to accounts that do not exist or are disabled.
func (s *Server) resolveIdentityAccounts(ctx context.Context, in []CloudflareIdentity) ([]CloudflareIdentity, error) {
	out := make([]CloudflareIdentity, 0, len(in))
	for _, m := range in {
		var username string
		var disabled int
		err := s.db.Main.QueryRowContext(ctx, "SELECT username, disabled FROM users WHERE id = ?", m.UserID).Scan(&username, &disabled)
		if err != nil || disabled != 0 {
			return nil, errors.New("one of the chosen accounts no longer exists or is disabled")
		}
		out = append(out, CloudflareIdentity{Email: m.Email, UserID: m.UserID, Username: username})
	}
	return out, nil
}

func writeCloudflareRefusal(w http.ResponseWriter, code, detail string) {
	writeJSON(w, http.StatusConflict, map[string]string{"detail": detail, "code": code})
}

// handlePatchCloudflare changes only the fields that are present in the request body.
//
// Turning on a requirement is refused unless the request that turns it on would itself pass
// the new rule through Cloudflare (which proves the path works for the owner), or comes from a
// browser on the machine Vibarr runs on. That keeps a typo from locking the owner out remotely.
func (s *Server) handlePatchCloudflare(w http.ResponseWriter, r *http.Request) {
	var in cloudflarePatch
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	c := s.cloudflare
	prev, prevVerifier, ranges := c.snapshot()
	prev = prev.clone()
	next := prev.clone()
	if in.Setup != nil {
		next.Setup = strings.TrimSpace(*in.Setup)
	}
	if in.PublicHost != nil {
		next.PublicHost = *in.PublicHost
	}
	if in.TeamName != nil {
		next.TeamName = *in.TeamName
	}
	if in.Audience != nil {
		next.Audience = *in.Audience
	}
	if in.RequireAccessToken != nil {
		next.RequireAccessToken = *in.RequireAccessToken
	}
	if in.AllowAPIKeys != nil {
		next.AllowAPIKeys = *in.AllowAPIKeys
	}
	if in.OnlyViaCloudflare != nil {
		next.OnlyViaCloudflare = *in.OnlyViaCloudflare
	}
	if in.IdentityLogin != nil {
		next.IdentityLogin = *in.IdentityLogin
	}
	if in.IdentityMap != nil {
		next.IdentityMap = *in.IdentityMap
	}
	if in.OnlyViaCloudflare != nil && *in.OnlyViaCloudflare && next.Setup != cfSetupProxied {
		writeError(w, http.StatusBadRequest, "\"only through Cloudflare\" is for a reverse proxy or forwarded port behind Cloudflare's proxy")
		return
	}
	next, err := normalizeCloudflareConfig(next)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if in.IdentityMap != nil {
		if next.IdentityMap, err = s.resolveIdentityAccounts(r.Context(), next.IdentityMap); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	identityConfigChanged := (next.IdentityLogin && !prev.IdentityLogin) ||
		!slices.Equal(prev.IdentityMap, next.IdentityMap) ||
		(next.IdentityLogin && (prev.TeamName != next.TeamName || prev.Audience != next.Audience || prev.Setup != next.Setup))
	if identityConfigChanged {
		caller, ok := auth.UserFromContext(r.Context())
		if !ok || caller == nil || caller.AuthMethod != "session" {
			writeError(w, http.StatusForbidden, "Changing Cloudflare identity sign-in requires an interactive owner password session")
			return
		}
	}

	sameMachine := isSameMachineRequest(r)
	accessChanged := prev.TeamName != next.TeamName || prev.Audience != next.Audience
	if next.RequireAccessToken && (!prev.RequireAccessToken || accessChanged) && !sameMachine {
		verifier := prevVerifier
		if accessChanged || verifier == nil {
			verifier = c.newVerifier(next.TeamName, next.Audience)
		}
		if _, err := verifier.verify(r.Context(), singleHeader(r, accessTokenHeader)); err != nil {
			writeCloudflareRefusal(w, "proof_token_"+accessErrorCode(err),
				"Not turned on: this request did not carry a valid Cloudflare sign-in token for that team and application. Open Vibarr through your public address, sign in on Cloudflare's screen, and turn it on from there.")
			return
		}
	}
	if next.OnlyViaCloudflare && !prev.OnlyViaCloudflare && !sameMachine {
		if !c.view(r, ranges).hopIsEdge {
			writeCloudflareRefusal(w, "proof_edge",
				"Not turned on: this request did not arrive from Cloudflare's address ranges. Open Vibarr through your public address and turn it on from there.")
			return
		}
	}

	if err := s.saveHostingSetting(r.Context(), cloudflareSettingsKey, next); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save cloudflare settings")
		return
	}
	c.setConfig(next)
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{"namespace": "hosting"}, "settings", "cloudflare")
	writeJSON(w, http.StatusOK, s.cloudflareStatus(r.Context()))
}

type cfCheckLine struct {
	ID     string            `json:"id"`
	State  string            `json:"state"`
	Code   string            `json:"code"`
	Params map[string]string `json:"params,omitempty"`
}

type cfTrustSuggestion struct {
	Address string `json:"address"`
	Network string `json:"network,omitempty"`
}

// isLocalGateway reports whether peer is the first host (.1) of one of this machine's own
// subnets (such as a container bridge gateway or LAN router) and not one of this machine's own IPs.
func (c *cloudflareState) isLocalGateway(peer netip.Addr) bool {
	addrs, err := c.ifaceAddrs()
	if err != nil || !peer.IsValid() {
		return false
	}
	peer = peer.Unmap()
	gateway := false
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		own, ok := netip.AddrFromSlice(ipnet.IP)
		if !ok {
			continue
		}
		own = own.Unmap()
		if own == peer {
			return false
		}
		ones, _ := ipnet.Mask.Size()
		if own.Is4() {
			ones -= 8 * (len(ipnet.Mask) - 4)
		}
		if own.Is4() != peer.Is4() || ones < 0 || ones >= own.BitLen() {
			continue
		}
		pfx := netip.PrefixFrom(own, ones).Masked()
		if pfx.Contains(peer) && pfx.Addr().Next() == peer {
			gateway = true
		}
	}
	return gateway
}

// trustSuggestion proposes the narrowest trusted-proxy entry for the peer of this request: the
// single address, plus (as an explicit alternative) the private network Vibarr shares with it.
// Only a loopback or private peer that carries Cloudflare's headers is ever proposed.
func (c *cloudflareState) trustSuggestion(r *http.Request, cfg CloudflareConfig, v cloudflareView, ranges cloudflareRanges) *cfTrustSuggestion {
	if !v.peer.IsValid() || v.peerTrusted || !v.hasEdgeHeaders || !(v.peer.IsPrivate() || v.peer.IsLoopback()) || c.isLocalGateway(v.peer) {
		return nil
	}
	if cfg.Setup == cfSetupProxied {
		parts := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		last, ok := parseRemoteAddr(parts[len(parts)-1])
		if !ok || !ranges.contains(last) {
			return nil
		}
	}
	out := &cfTrustSuggestion{Address: netip.PrefixFrom(v.peer, v.peer.BitLen()).String()}
	if pfx, ok := c.localNetworkOf(v.peer); ok {
		out.Network = pfx.String()
	}
	return out
}

func cloudflarePathCode(r *http.Request, cfg CloudflareConfig, v cloudflareView, suggestion *cfTrustSuggestion) string {
	switch {
	case v.directLocal && cfg.PublicHost != "" && strings.EqualFold(hostOnly(r.Host), cfg.PublicHost):
		return "public_name_no_headers"
	case v.directLocal && isSameMachineRequest(r):
		return "same_machine"
	case v.directLocal:
		return "local"
	case arrivedThroughCloudflare(cfg, v):
		return "cloudflare"
	case suggestion != nil:
		return "cloudflare_untrusted"
	case v.hasEdgeHeaders:
		return "edge_unverified"
	case v.forwarded:
		return "other_proxy"
	default:
		return "public_direct"
	}
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}

func visitorSawHTTPS(r *http.Request) bool {
	if forwardedProtoIsHTTPS(r) {
		return true
	}
	var visitor struct {
		Scheme string `json:"scheme"`
	}
	return json.Unmarshal([]byte(r.Header.Get("CF-Visitor")), &visitor) == nil && strings.EqualFold(visitor.Scheme, "https")
}

// handleCloudflareCheck evaluates the very request the owner's browser just made and reports,
// line by line, how it reached Vibarr. Optional team_name and audience values are checked
// against the token on this request before anything is saved.
func (s *Server) handleCloudflareCheck(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TeamName string `json:"team_name"`
		Audience string `json:"audience"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	c := s.cloudflare
	cfg, verifier, ranges := c.snapshot()
	v := c.view(r, ranges)
	suggestion := c.trustSuggestion(r, cfg, v, ranges)
	path := cloudflarePathCode(r, cfg, v, suggestion)
	throughCloudflare := path == "cloudflare"
	lines := []cfCheckLine{}
	add := func(id, state, code string, params map[string]string) {
		lines = append(lines, cfCheckLine{ID: id, State: state, Code: code, Params: params})
	}
	peer := ""
	if v.peer.IsValid() {
		peer = v.peer.String()
	}
	publicURL := ""
	if cfg.PublicHost != "" {
		publicURL = "https://" + cfg.PublicHost + s.hosting.getConfig().BaseURL + "/"
	}

	if c.disabled {
		add("hatch", "warn", "hatch_active", map[string]string{"env": cloudflareDisableEnv})
	}
	pathState := map[string]string{
		"cloudflare": "ok", "local": "info", "same_machine": "info", "cloudflare_untrusted": "warn",
		"edge_unverified": "bad", "other_proxy": "bad", "public_direct": "bad", "public_name_no_headers": "bad",
	}[path]
	add("path", pathState, "path_"+path, map[string]string{"peer": peer, "url": publicURL, "setup": cfg.Setup})

	switch {
	case throughCloudflare && visitorSawHTTPS(r):
		add("https", "ok", "https_yes", nil)
	case throughCloudflare:
		add("https", "warn", "https_no", nil)
	case r.TLS != nil:
		add("https", "ok", "https_yes", nil)
	case v.directLocal:
		add("https", "info", "https_local", nil)
	}

	visitor := s.hosting.clientIP(r).String()
	visitorState, visitorCode := "info", "visitor_address"
	if path == "cloudflare_untrusted" {
		visitorState, visitorCode = "warn", "visitor_is_proxy"
	}
	add("visitor", visitorState, visitorCode, map[string]string{"ip": visitor})

	if throughCloudflare {
		add("peer", "ok", "peer_expected", map[string]string{"peer": peer})
	}

	// Sign-in token: verified against the draft values when given, otherwise the saved ones.
	token := singleHeader(r, accessTokenHeader)
	detectedTeam, detectedAuds := peekAccessToken(token)
	team, audience := cfg.TeamName, cfg.Audience
	draftErr := ""
	if strings.TrimSpace(body.TeamName) != "" || strings.TrimSpace(body.Audience) != "" {
		t, errT := normalizeTeamName(body.TeamName)
		a, errA := normalizeAudience(body.Audience)
		switch {
		case errT != nil:
			draftErr = "team"
		case errA != nil:
			draftErr = "audience"
		default:
			team, audience = t, a
			if verifier == nil || verifier.team != team || verifier.audience != audience {
				verifier = c.newVerifier(team, audience)
			}
		}
	}
	tokenInfo := map[string]any{
		"present": token != "", "valid": false, "code": "",
		"detected_team": detectedTeam, "detected_audience": "",
	}
	if len(detectedAuds) > 0 {
		tokenInfo["detected_audience"] = detectedAuds[0]
	}
	tokenValid := false
	switch {
	case draftErr != "":
		tokenInfo["code"] = "input_" + draftErr
		add("token", "bad", "token_input_"+draftErr, nil)
	case team == "" && token != "" && detectedTeam != "":
		add("token", "info", "token_detected", map[string]string{"team": detectedTeam})
	case team == "":
	case token == "" && !throughCloudflare:
		tokenInfo["code"] = "missing"
		add("token", "info", "token_local", map[string]string{"url": publicURL})
	default:
		claims, err := verifier.verify(r.Context(), token)
		if err == nil {
			tokenValid = true
			tokenInfo["valid"] = true
			tokenInfo["code"] = "ok"
			if claims.Email != "" {
				tokenInfo["email"] = claims.Email
				add("token", "ok", "token_ok", map[string]string{"email": claims.Email})
			} else {
				add("token", "ok", "token_ok_service", nil)
			}
		} else {
			code := accessErrorCode(err)
			tokenInfo["code"] = code
			add("token", "bad", "token_"+code, map[string]string{"team": team, "detected_team": detectedTeam, "host": cfg.PublicHost})
		}
	}

	if throughCloudflare {
		if s.listensOnLoopbackOnly() {
			add("local", "info", "local_this_machine", nil)
		} else {
			add("local", "info", "local_reachable", nil)
		}
	}
	exposureState, exposureCode := "info", "exposure_check"
	if cfg.Setup == cfSetupProxied && !cfg.OnlyViaCloudflare {
		exposureState, exposureCode = "warn", "exposure_proxied"
	}
	add("exposure", exposureState, exposureCode, map[string]string{"port": strconv.Itoa(s.cfg.Port)})

	if cfg.Setup == cfSetupProxied {
		age := rangesAgeDays(ranges, c.now())
		state, code := "info", "ranges_info"
		if age > cloudflareRangesStaleDays {
			state, code = "warn", "ranges_old"
		}
		add("ranges", state, code, map[string]string{"updated": ranges.Updated, "count": strconv.Itoa(len(ranges.V4) + len(ranges.V6))})
	}

	sameMachine := isSameMachineRequest(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"path":             path,
		"lines":            lines,
		"peer":             peer,
		"visitor_ip":       visitor,
		"public_url":       publicURL,
		"token":            tokenInfo,
		"suggest_trust":    suggestion,
		"same_machine":     sameMachine,
		"can_enable_token": team != "" && draftErr == "" && (sameMachine || tokenValid),
		"can_enable_only":  cfg.Setup == cfSetupProxied && (sameMachine || v.hopIsEdge),
	})
}

// handleCloudflareProbe asks for Vibarr's own health page through the public address, from the
// outside in, so the owner can test the route without leaving the home network. It only ever
// connects to public addresses over HTTPS and never follows a redirect.
func (s *Server) handleCloudflareProbe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PublicHost string `json:"public_host"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	c := s.cloudflare
	host := c.config().PublicHost
	if strings.TrimSpace(body.PublicHost) != "" {
		h, err := normalizePublicHost(body.PublicHost)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		host = h
	}
	if host == "" {
		writeError(w, http.StatusBadRequest, "enter your public address first")
		return
	}
	c.outbound(host, "Cloudflare setup: public address test")
	state, code, status := c.probe(r.Context(), host, s.hosting.getConfig().BaseURL)
	params := map[string]string{"host": host}
	if status > 0 {
		params["status"] = strconv.Itoa(status)
	}
	writeJSON(w, http.StatusOK, cfCheckLine{ID: "probe", State: state, Code: code, Params: params})
}

func (c *cloudflareState) probe(ctx context.Context, host, basePath string) (state, code string, status int) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.probeURL(host, basePath), nil)
	if err != nil {
		return "bad", "probe_unreachable", 0
	}
	resp, err := c.client.Do(req)
	if err != nil {
		var dnsErr *net.DNSError
		var certErr *tls.CertificateVerificationError
		var unknownAuthority x509.UnknownAuthorityError
		switch {
		case errors.As(err, &dnsErr):
			return "bad", "probe_dns", 0
		case errors.Is(err, context.DeadlineExceeded):
			return "bad", "probe_timeout", 0
		case errors.Is(err, errNonPublicDial):
			return "bad", "probe_private", 0
		case errors.As(err, &certErr), errors.As(err, &unknownAuthority):
			return "bad", "probe_certificate", 0
		}
		return "bad", "probe_unreachable", 0
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	throughEdge := resp.Header.Get("CF-Ray") != "" || strings.EqualFold(resp.Header.Get("Server"), "cloudflare")
	var health struct {
		App  string `json:"app"`
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &health)
	if status >= 300 && status < 400 {
		if loc, err := url.Parse(resp.Header.Get("Location")); err == nil && strings.HasSuffix(loc.Hostname(), accessTeamDomain) {
			return "ok", "probe_signin", status
		}
	}
	switch {
	case !throughEdge:
		return "bad", "probe_not_cloudflare", status
	case status == http.StatusOK && health.App == "Vibarr":
		return "ok", "probe_ok", status
	case status == http.StatusForbidden && health.Code == "cloudflare_required":
		return "warn", "probe_reached_gate", status
	case status == http.StatusOK:
		return "bad", "probe_other_app", status
	case slices.Contains([]int{502, 503, 504, 521, 522, 523, 530}, status):
		return "bad", "probe_tunnel_down", status
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "warn", "probe_blocked", status
	}
	return "bad", "probe_unexpected", status
}

type cfChange struct {
	Field string `json:"field"`
	From  string `json:"from"`
	To    string `json:"to"`
}

// cloudflareUndo remembers what the one-click apply changed, so undo reverts exactly that and
// leaves every other hosting setting as the owner has it now.
type cloudflareUndo struct {
	Changes    []cfChange `json:"changes"`
	Setup      string     `json:"setup"`
	PublicHost string     `json:"public_host"`
	SavedAt    string     `json:"saved_at"`
}

// planCloudflareApply works out the Vibarr settings that match the chosen setup. It only ever
// adds: the public address as a trusted origin, the single observed tunnel or proxy peer (or,
// when the owner picks it, the private network shared with that peer) as a trusted proxy, and
// the visitor-address header for a tunnel. Public addresses and Cloudflare's ranges are never
// added as trusted proxies, because a trusted proxy may also assert sign-in headers.
// peerPending reports that the tunnel or proxy peer could not be seen on this request.
func (s *Server) planCloudflareApply(r *http.Request, setup, host, trust string) (hosting HostingConfig, cfg CloudflareConfig, changes []cfChange, peerPending bool, err error) {
	c := s.cloudflare
	hosting = s.hosting.getConfig()
	cfg, _, ranges := c.snapshot()
	cfg = cfg.clone()
	changes = []cfChange{}

	switch setup {
	case cfSetupTunnelDocker, cfSetupTunnelHost, cfSetupProxied:
	default:
		return hosting, cfg, nil, false, errors.New("choose how Vibarr is reached first")
	}
	if host, err = normalizePublicHost(host); err != nil {
		return hosting, cfg, nil, false, err
	}
	if host == "" {
		return hosting, cfg, nil, false, errors.New("enter your public address first")
	}
	if cfg.Setup != setup {
		changes = append(changes, cfChange{Field: "setup", From: cfg.Setup, To: setup})
		if setup == cfSetupProxied {
			changes = append(changes, cfChange{Field: "visitor_address", To: "cloudflare_ranges"})
		}
	}
	if cfg.PublicHost != host {
		changes = append(changes, cfChange{Field: "public_host", From: cfg.PublicHost, To: host})
	}
	cfg.Setup, cfg.PublicHost = setup, host
	if setup != cfSetupProxied {
		cfg.OnlyViaCloudflare = false
	}

	origin := "https://" + host
	if !slices.Contains(hosting.TrustedOrigins, origin) {
		hosting.TrustedOrigins = append(hosting.TrustedOrigins, origin)
		changes = append(changes, cfChange{Field: "trusted_origin", To: origin})
	}
	if hosting.CookieSecureMode == "never" {
		hosting.CookieSecureMode = "auto"
		changes = append(changes, cfChange{Field: "cookie_secure_mode", From: "never", To: "auto"})
	}

	v := c.view(r, ranges)
	suggestion := c.trustSuggestion(r, cfg, v, ranges)
	if suggestion != nil {
		entry := suggestion.Address
		if trust == "network" && suggestion.Network != "" {
			entry = suggestion.Network
		}
		hosting.TrustedProxies = append(hosting.TrustedProxies, entry)
		changes = append(changes, cfChange{Field: "trusted_proxy", To: entry})
	}
	if setup != cfSetupProxied && !hosting.TrustCloudflare {
		hosting.TrustCloudflare = true
		changes = append(changes, cfChange{Field: "trust_cloudflare", From: "off", To: "on"})
	}
	peerPending = suggestion == nil && !arrivedThroughCloudflare(cfg, v)
	return hosting, cfg, changes, peerPending, nil
}

// handleCloudflareApply previews (dry_run) or applies the matching settings in one action and
// records what it changed so the change can be undone.
func (s *Server) handleCloudflareApply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Setup      string `json:"setup"`
		PublicHost string `json:"public_host"`
		Trust      string `json:"trust"`
		DryRun     bool   `json:"dry_run"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	c := s.cloudflare
	prevHosting := s.hosting.getConfig()
	prevCfg, _, ranges := c.snapshot()
	hosting, cfg, changes, peerPending, err := s.planCloudflareApply(r, body.Setup, body.PublicHost, body.Trust)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	out := map[string]any{
		"changes":       changes,
		"peer_pending":  peerPending,
		"suggest_trust": c.trustSuggestion(r, cfg, c.view(r, ranges), ranges),
		"applied":       false,
	}
	if body.DryRun {
		writeJSON(w, http.StatusOK, out)
		return
	}
	if caller, ok := auth.UserFromContext(r.Context()); !ok || caller == nil || caller.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Applying Cloudflare reverse proxy settings requires an interactive owner password session")
		return
	}
	if len(changes) > 0 {
		undo := cloudflareUndo{Setup: prevCfg.Setup, PublicHost: prevCfg.PublicHost}
		_ = readSetting(r.Context(), s.db.Main, cloudflareUndoSettingsKey, &undo)
		undo.Changes = append(undo.Changes, changes...)
		undo.SavedAt = c.now().UTC().Format(time.RFC3339)
		if err := s.storeHostingAndCloudflare(r.Context(), hosting, cfg, prevHosting, hostingSettingRow{cloudflareUndoSettingsKey, undo}); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{"namespace": "hosting"}, "settings", "cloudflare")
	}
	out["applied"] = true
	out["status"] = s.cloudflareStatus(r.Context())
	writeJSON(w, http.StatusOK, out)
}

// storeHostingAndCloudflare applies both configurations and saves them, with any extra rows, in
// one step. When saving fails nothing is stored and the previous hosting configuration is
// restored in memory.
func (s *Server) storeHostingAndCloudflare(ctx context.Context, hosting HostingConfig, cfg CloudflareConfig, prevHosting HostingConfig, extra ...hostingSettingRow) error {
	if s.getAuthMode() == "proxy_auth" {
		if err := validateProxiesForProxyAuth(hosting.TrustedProxies); err != nil {
			return err
		}
	}
	if err := s.hosting.apply(hosting); err != nil {
		return err
	}
	rows := append(slices.Clone(extra),
		hostingSettingRow{hostingKey, s.hosting.getConfig()},
		hostingSettingRow{cloudflareSettingsKey, cfg})
	if err := s.saveHostingSettings(ctx, rows...); err != nil {
		_ = s.hosting.apply(prevHosting)
		return errors.New("failed to save hosting and cloudflare settings")
	}
	s.cloudflare.setConfig(cfg)
	return nil
}

func withoutEntry(list []string, entry string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(s string) bool { return s == entry })
}

// handleCloudflareUndo reverts what the one-click apply changed. It is refused while a
// Cloudflare requirement is on, because removing the trusted peer under an active requirement
// could shut out visitors who come through Cloudflare.
func (s *Server) handleCloudflareUndo(w http.ResponseWriter, r *http.Request) {
	if caller, ok := auth.UserFromContext(r.Context()); !ok || caller == nil || caller.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Undoing Cloudflare reverse proxy settings requires an interactive owner password session")
		return
	}
	c := s.cloudflare
	cfg := c.config()
	if cfg.RequireAccessToken || cfg.OnlyViaCloudflare {
		writeCloudflareRefusal(w, "undo_requirement_on", "Turn off \"require sign-in\" and \"only through Cloudflare\" first, then undo.")
		return
	}
	var undo cloudflareUndo
	if !readSetting(r.Context(), s.db.Main, cloudflareUndoSettingsKey, &undo) {
		writeError(w, http.StatusNotFound, "nothing to undo")
		return
	}
	prevHosting := s.hosting.getConfig()
	hosting := s.hosting.getConfig()
	for _, ch := range undo.Changes {
		switch ch.Field {
		case "trusted_origin":
			hosting.TrustedOrigins = withoutEntry(hosting.TrustedOrigins, ch.To)
		case "trusted_proxy":
			hosting.TrustedProxies = withoutEntry(hosting.TrustedProxies, ch.To)
		case "cookie_secure_mode":
			hosting.CookieSecureMode = ch.From
		case "trust_cloudflare":
			hosting.TrustCloudflare = false
		}
	}
	cfg.Setup, cfg.PublicHost = undo.Setup, undo.PublicHost
	if err := s.storeHostingAndCloudflare(r.Context(), hosting, cfg, prevHosting); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_ = s.deleteHostingSetting(r.Context(), cloudflareUndoSettingsKey)
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{"namespace": "hosting"}, "settings", "cloudflare")
	writeJSON(w, http.StatusOK, s.cloudflareStatus(r.Context()))
}

// handleCloudflareRangesRefresh downloads Cloudflare's published address ranges when the owner
// asks for it. Vibarr never refreshes them on its own, and never at all unless the setup that
// uses them is active. A failed or implausible download leaves the current list in place.
func (s *Server) handleCloudflareRangesRefresh(w http.ResponseWriter, r *http.Request) {
	c := s.cloudflare
	if c.config().Setup != cfSetupProxied {
		writeCloudflareRefusal(w, "ranges_not_needed", "The address ranges are only used when Cloudflare sits in front of a reverse proxy or forwarded port.")
		return
	}
	c.outbound("www.cloudflare.com", "Cloudflare address ranges (refresh requested by the owner)")
	fresh, err := fetchCloudflareRanges(r.Context(), c.client, c.rangesV4URL, c.rangesV6URL, c.now())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"detail": "Could not refresh the address ranges; the current list stays in use. (" + err.Error() + ")",
			"code":   "ranges_refresh_failed",
		})
		return
	}
	if err := s.saveHostingSetting(r.Context(), cloudflareRangesSettingsKey, fresh); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save the address ranges")
		return
	}
	c.setRanges(fresh)
	writeJSON(w, http.StatusOK, s.cloudflareStatus(r.Context()))
}

package vpn

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/movies"
)

const (
	SettingsNamespace  = "vpn"
	healthyCacheTTL    = 10 * time.Second
	unhealthyCacheTTL  = 5 * time.Second
	statusPersistEvery = 5 * time.Minute
	// portRetryEvery is how long background checks wait before they hand on the same port again
	// after a failed sync.
	portRetryEvery = 10 * time.Minute
)

// Config represents persisted VPN Kill-Switch & Provider settings in settings (namespace='vpn').
// Sensitive secrets (gluetun_api_key) are strictly write-only and NEVER included in Config.
type Config struct {
	KillSwitchEnabled      bool   `json:"kill_switch_enabled"`
	GluetunControlURL      string `json:"gluetun_control_url"`
	GluetunAuth            string `json:"gluetun_auth"` // none | apikey | basic
	GluetunUsername        string `json:"gluetun_username"`
	HasGluetunAPIKey       bool   `json:"has_gluetun_api_key"`
	FailClosedOnProbeError bool   `json:"fail_closed_on_probe_error"`
	Provider               string `json:"provider"`
	VPNType                string `json:"vpn_type"` // wireguard | openvpn | ""
	ServerCountries        string `json:"server_countries"`
	ServerRegions          string `json:"server_regions"`
	PortForwarding         bool   `json:"port_forwarding"`
	StaticForwardedPort    int    `json:"static_forwarded_port"`
	LastStatus             string `json:"last_status"` // connected | disconnected | unreachable | auth_failed | unknown
	LastPublicIP           string `json:"last_public_ip"`
	LastCheckedAt          string `json:"last_checked_at"`
}

// ConfigPatch holds owner-writable VPN settings fields.
type ConfigPatch struct {
	KillSwitchEnabled      *bool   `json:"kill_switch_enabled"`
	GluetunControlURL      *string `json:"gluetun_control_url"`
	GluetunAuth            *string `json:"gluetun_auth"`
	GluetunUsername        *string `json:"gluetun_username"`
	GluetunAPIKey          *string `json:"gluetun_api_key"`
	FailClosedOnProbeError *bool   `json:"fail_closed_on_probe_error"`
	Provider               *string `json:"provider"`
	VPNType                *string `json:"vpn_type"`
	ServerCountries        *string `json:"server_countries"`
	ServerRegions          *string `json:"server_regions"`
	PortForwarding         *bool   `json:"port_forwarding"`
	StaticForwardedPort    *int    `json:"static_forwarded_port"`
}

type Decision struct {
	Allowed  bool   `json:"allowed"`
	Status   string `json:"status"` // connected | disconnected | unreachable | auth_failed | disabled | unconfigured
	Reason   string `json:"reason"`
	PublicIP string `json:"public_ip"`
}

type ProbeFunc func(ctx context.Context, controlURL string, auth ControlAuth) (GluetunStatus, error)

// Guard enforces the VPN Kill-Switch for torrent grabs with short-lived probe caching and
// rate-limited DB status updates.
type Guard struct {
	db     *db.Manager
	bus    *events.Bus
	ledger *movies.Service
	probe  ProbeFunc
	now    func() time.Time

	probeMu           sync.Mutex // serializes live Gluetun probes without blocking Invalidate/state reads
	lastRecheckStatus string     // last tunnel status observed by Recheck (guarded by probeMu)
	routeMu           sync.Mutex // one route check at a time
	mu                sync.Mutex
	hasCache          bool
	cached            Decision
	cachedURL         string
	cachedAt          time.Time
	lastPersisted     time.Time
	lastSavedState    string
	lastFwdPort       int
	watchedPort       int // port last handed on by a background check
	watchedPortAt     time.Time
	lastBlockNotifyAt time.Time
	lastBlockStatus   string
	suppressedBlocks  int
	onForwardedPort   func(ctx context.Context, port int)
	onTunnelLost      func(ctx context.Context)

	// interval is the base check interval of Watch; a tunnel status older than twice that is
	// not trusted. live is the last probe result seen by this process.
	interval    time.Duration
	live        liveStatus
	route       routeVerdict
	egress      EgressFunc
	localTunnel func() bool
	ipv6Bypass  func(ctx context.Context) bool
	busy        func() bool
	routeWanted atomic.Bool
	kicking     atomic.Bool

	// Asynchronous VPN callbacks (forwarded-port sync, recovery notifications) are tracked under
	// cbMu/cbWG so exclusive maintenance and shutdown cancel and wait for every callback to finish.
	cbMu       sync.Mutex
	cbDraining bool
	cbCtx      context.Context
	cbCancel   context.CancelFunc
	cbWG       sync.WaitGroup
}

// liveStatus is a tunnel status this process saw itself.
type liveStatus struct {
	status string
	ip     string
	url    string
	at     time.Time
}

func NewGuard(dbm *db.Manager, bus *events.Bus, ledger *movies.Service) *Guard {
	return &Guard{
		db:     dbm,
		bus:    bus,
		ledger: ledger,
		probe: func(ctx context.Context, u string, auth ControlAuth) (GluetunStatus, error) {
			return ProbeGluetun(ctx, u, auth, ledger)
		},
		now:         time.Now,
		interval:    defaultCheckInterval,
		egress:      lookupOwnPublicIP,
		localTunnel: hasTunnelInterface,
		ipv6Bypass:  ipv6LeavesOutsideTunnel,
	}
}

// SetEgressProbe overrides how Vibarr's own public address is found (used by unit tests).
func (g *Guard) SetEgressProbe(fn EgressFunc) {
	g.mu.Lock()
	g.egress = fn
	g.route = routeVerdict{}
	g.mu.Unlock()
}

// SetLocalTunnelCheck overrides the check for a VPN tunnel device in Vibarr's own network
// (used by unit tests).
func (g *Guard) SetLocalTunnelCheck(fn func() bool) {
	g.mu.Lock()
	g.localTunnel = fn
	g.route = routeVerdict{}
	g.mu.Unlock()
}

// SetIPv6BypassCheck overrides the check for IPv6 traffic leaving outside the VPN (used by unit tests).
func (g *Guard) SetIPv6BypassCheck(fn func(ctx context.Context) bool) {
	g.mu.Lock()
	g.ipv6Bypass = fn
	g.route = routeVerdict{}
	g.mu.Unlock()
}

// SetActivityCheck registers a report of whether torrents are running; Watch then checks the
// tunnel more often.
func (g *Guard) SetActivityCheck(fn func() bool) {
	g.mu.Lock()
	g.busy = fn
	g.mu.Unlock()
}

func (g *Guard) noteLive(controlURL, status, ip string) {
	g.mu.Lock()
	g.live = liveStatus{status: status, ip: ip, url: controlURL, at: g.now()}
	g.mu.Unlock()
}

// SetProbe overrides the live Gluetun probe function (used by unit tests).
func (g *Guard) SetProbe(fn ProbeFunc) {
	g.mu.Lock()
	g.probe = fn
	g.hasCache = false
	g.mu.Unlock()
}

// SetClock overrides the clock (used by unit tests).
func (g *Guard) SetClock(fn func() time.Time) {
	g.mu.Lock()
	g.now = fn
	g.mu.Unlock()
}

// SetOnForwardedPort registers an asynchronous callback invoked whenever Gluetun reports a new
// validated forwarded port (1024..65535) while PortForwarding is enabled.
func (g *Guard) SetOnForwardedPort(fn func(ctx context.Context, port int)) {
	g.mu.Lock()
	g.onForwardedPort = fn
	g.mu.Unlock()
}

// SetOnTunnelLost registers a callback run by Recheck when a connected tunnel is found down.
func (g *Guard) SetOnTunnelLost(fn func(ctx context.Context)) {
	g.mu.Lock()
	g.onTunnelLost = fn
	g.mu.Unlock()
}

// Recheck probes the saved Gluetun URL while the kill switch is on, records the result and
// returns the status ("" when the kill switch is off or not configured).
func (g *Guard) Recheck(ctx context.Context) string {
	g.probeMu.Lock()
	cfg, savedSecret, err := g.readConfigAndSecret(ctx)
	if err != nil || !cfg.KillSwitchEnabled || strings.TrimSpace(cfg.GluetunControlURL) == "" {
		g.probeMu.Unlock()
		return ""
	}
	g.mu.Lock()
	probeFn := g.probe
	g.mu.Unlock()

	auth := ControlAuth{Mode: cfg.GluetunAuth, Username: cfg.GluetunUsername, Secret: savedSecret}
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	st, err := probeFn(probeCtx, cfg.GluetunControlURL, auth)
	cancel()

	status, ip := "disconnected", ""
	switch {
	case errors.Is(err, ErrAuthFailed):
		status = "auth_failed"
	case errors.Is(err, ErrRedirect):
		status = "redirect_blocked"
	case errors.Is(err, ErrUnexpectedHTTP):
		status = "unknown"
	case err != nil:
		status = "unreachable"
	case st.StatusRouteMissing:
		status = "unknown"
	case st.Connected:
		status, ip = "connected", st.PublicIP
	}
	g.noteLive(cfg.GluetunControlURL, status, ip)
	prevStatus := g.lastRecheckStatus
	if prevStatus == "" {
		prevStatus = cfg.LastStatus
	}
	g.lastRecheckStatus = status
	var lost func(ctx context.Context)
	if status == cfg.LastStatus {
		g.RecordProbeResult(ctx, status, ip, false)
	} else {
		g.Invalidate()
		g.RecordProbeResult(ctx, status, ip, true)
	}
	if prevStatus == "connected" && status != "connected" {
		g.mu.Lock()
		lost = g.onTunnelLost
		g.mu.Unlock()
	}
	if status == "connected" {
		g.syncWatchedPort(ctx, cfg, st.ForwardedPort)
	}
	g.probeMu.Unlock()

	if lost != nil {
		lost(ctx)
	}
	if status == "connected" && g.routeWanted.Load() {
		g.verifyRoute(ctx, cfg.GluetunControlURL, ip)
	}
	return status
}

// Watch runs Recheck at once and then every interval until ctx is done, or every
// activeCheckInterval while torrents are running.
func (g *Guard) Watch(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = defaultCheckInterval
	}
	g.mu.Lock()
	g.interval = every
	g.mu.Unlock()
	for {
		g.Recheck(ctx)
		wait := every
		g.mu.Lock()
		busy := g.busy
		g.mu.Unlock()
		if busy != nil && busy() && activeCheckInterval < wait {
			wait = activeCheckInterval
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// ResetLastForwardedPort clears the remembered synced port so a failed sync will retry on the next probe.
func (g *Guard) ResetLastForwardedPort() {
	g.mu.Lock()
	g.lastFwdPort = 0
	g.mu.Unlock()
}

func (g *Guard) launchCallback(fn func(ctx context.Context)) bool {
	g.cbMu.Lock()
	if g.cbDraining {
		g.cbMu.Unlock()
		return false
	}
	if g.cbCtx == nil {
		g.cbCtx, g.cbCancel = context.WithCancel(context.Background())
	}
	cbCtx := g.cbCtx
	g.cbWG.Add(1)
	g.cbMu.Unlock()
	go func() {
		defer g.cbWG.Done()
		fn(cbCtx)
	}()
	return true
}

// DrainCallbacks blocks new asynchronous VPN callbacks, cancels any running ones, and waits for
// them to exit. Call ResumeCallbacks after exclusive maintenance finishes.
func (g *Guard) DrainCallbacks() {
	g.cbMu.Lock()
	g.cbDraining = true
	cancel := g.cbCancel
	g.cbCtx = nil
	g.cbCancel = nil
	g.cbMu.Unlock()
	if cancel != nil {
		cancel()
	}
	g.cbWG.Wait()
}

// ResumeCallbacks re-enables asynchronous VPN callbacks after exclusive maintenance completes.
func (g *Guard) ResumeCallbacks() {
	g.cbMu.Lock()
	g.cbDraining = false
	g.cbMu.Unlock()
}

// maybeNotifyForwardedPortLocked fires onForwardedPort asynchronously when the effective port changes.
// Falls back to cfg.StaticForwardedPort (AirVPN / custom static port setups) when Gluetun reports 0.
// Caller holds g.mu.
func (g *Guard) maybeNotifyForwardedPortLocked(ctx context.Context, cfg Config, port int) {
	if !cfg.PortForwarding || g.onForwardedPort == nil {
		return
	}
	if port < 1024 || port > 65535 {
		if cfg.StaticForwardedPort >= 1024 && cfg.StaticForwardedPort <= 65535 {
			port = cfg.StaticForwardedPort
		} else {
			return
		}
	}
	if port == g.lastFwdPort {
		return
	}
	cb := g.onForwardedPort
	if !g.launchCallback(func(cbCtx context.Context) {
		cb(cbCtx, port)
	}) {
		return
	}
	g.lastFwdPort = port
}

// syncWatchedPort hands on the port seen by a background check. A provider that assigns its port
// automatically has none for a moment after a reconnect; a leftover static port is not used then.
func (g *Guard) syncWatchedPort(ctx context.Context, cfg Config, port int) {
	if port < 1024 || port > 65535 {
		if preset, ok := FindPreset(cfg.Provider); ok && preset.PortForward == "auto" {
			return
		}
		port = cfg.StaticForwardedPort
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if port == g.watchedPort && now.Sub(g.watchedPortAt) < portRetryEvery {
		return
	}
	g.watchedPort, g.watchedPortAt = port, now
	g.maybeNotifyForwardedPortLocked(ctx, cfg, port)
}

// Invalidate clears cached probe status so the next check probes live immediately.
func (g *Guard) Invalidate() {
	g.mu.Lock()
	g.hasCache = false
	g.cached = Decision{}
	g.cachedURL = ""
	g.cachedAt = time.Time{}
	g.mu.Unlock()
}

func (g *Guard) readConfigAndSecret(ctx context.Context) (Config, string, error) {
	cfg := Config{
		KillSwitchEnabled:      false,
		GluetunControlURL:      "",
		GluetunAuth:            "none",
		FailClosedOnProbeError: true,
		LastStatus:             "unknown",
	}
	var secret string
	if g.db == nil {
		return cfg, "", nil
	}
	rows, err := g.db.ReadMain().QueryContext(ctx, "SELECT key, value_json FROM settings WHERE namespace = ?", SettingsNamespace)
	if err != nil {
		return cfg, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			continue
		}
		switch k {
		case "kill_switch_enabled":
			var b bool
			if json.Unmarshal([]byte(v), &b) == nil {
				cfg.KillSwitchEnabled = b
			} else {
				// Fail closed on corrupted or non-boolean kill_switch_enabled values (e.g. "true")
				// so a malformed setting never silently disables torrent VPN protection.
				trimmed := strings.ToLower(strings.Trim(strings.TrimSpace(v), `"`))
				if trimmed == "false" || trimmed == "0" || trimmed == "" {
					cfg.KillSwitchEnabled = false
				} else {
					slog.Warn("vpn guard: malformed kill_switch_enabled setting; failing closed", "raw", v)
					cfg.KillSwitchEnabled = true
				}
			}
		case "gluetun_control_url":
			var s string
			if json.Unmarshal([]byte(v), &s) == nil {
				cfg.GluetunControlURL = s
			}
		case "gluetun_auth":
			var s string
			if json.Unmarshal([]byte(v), &s) == nil && s != "" {
				cfg.GluetunAuth = s
			}
		case "gluetun_username":
			var s string
			if json.Unmarshal([]byte(v), &s) == nil {
				cfg.GluetunUsername = s
			}
		case "gluetun_api_key":
			var rawKey string
			if json.Unmarshal([]byte(v), &rawKey) == nil && rawKey != "" {
				dec := g.db.MustDecryptSecret("vpn.gluetun_api_key", rawKey)
				if dec != "" {
					secret = dec
					cfg.HasGluetunAPIKey = true
				}
			}
		case "fail_closed_on_probe_error":
			var b bool
			if json.Unmarshal([]byte(v), &b) == nil {
				cfg.FailClosedOnProbeError = b
			}
		case "provider":
			var s string
			if json.Unmarshal([]byte(v), &s) == nil {
				cfg.Provider = s
			}
		case "vpn_type":
			var s string
			if json.Unmarshal([]byte(v), &s) == nil {
				cfg.VPNType = s
			}
		case "server_countries":
			var s string
			if json.Unmarshal([]byte(v), &s) == nil {
				cfg.ServerCountries = s
			}
		case "server_regions":
			var s string
			if json.Unmarshal([]byte(v), &s) == nil {
				cfg.ServerRegions = s
			}
		case "port_forwarding":
			var b bool
			if json.Unmarshal([]byte(v), &b) == nil {
				cfg.PortForwarding = b
			}
		case "static_forwarded_port":
			var p int
			if json.Unmarshal([]byte(v), &p) == nil {
				cfg.StaticForwardedPort = p
			}
		case "last_status":
			var s string
			if json.Unmarshal([]byte(v), &s) == nil && s != "" {
				cfg.LastStatus = s
			}
		case "last_public_ip":
			var s string
			if json.Unmarshal([]byte(v), &s) == nil {
				cfg.LastPublicIP = s
			}
		case "last_checked_at":
			var s string
			if json.Unmarshal([]byte(v), &s) == nil {
				cfg.LastCheckedAt = s
			}
		}
	}
	if err := rows.Err(); err != nil {
		return cfg, "", err
	}
	return cfg, secret, nil
}

// GetConfig reads the persisted VPN Kill-Switch & provider configuration (secrets redacted).
func (g *Guard) GetConfig(ctx context.Context) Config {
	cfg, _, _ := g.readConfigAndSecret(ctx)
	return cfg
}

func effectiveControlPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	default:
		return ""
	}
}

// controlURLRequiresSecretClear reports whether a Gluetun control URL change must drop its saved
// secret: host change, port change (except default-port http -> https upgrade), or https -> http downgrade.
func controlURLRequiresSecretClear(curURL, nextURL string) bool {
	if strings.TrimSpace(curURL) == "" {
		return false
	}
	if strings.TrimSpace(nextURL) == "" {
		return true
	}
	u1, err1 := url.Parse(strings.TrimSpace(curURL))
	u2, err2 := url.Parse(strings.TrimSpace(nextURL))
	if err1 != nil || err2 != nil {
		return true
	}
	h1 := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u1.Hostname()), "."))
	h2 := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u2.Hostname()), "."))
	if h1 != h2 {
		return true
	}
	s1 := strings.ToLower(strings.TrimSpace(u1.Scheme))
	s2 := strings.ToLower(strings.TrimSpace(u2.Scheme))
	if s1 == "https" && s2 != "https" {
		return true
	}
	defaultHTTPToHTTPS := s1 == "http" && s2 == "https" && u1.Port() == "" && u2.Port() == ""
	if !defaultHTTPToHTTPS && effectiveControlPort(u1) != effectiveControlPort(u2) {
		return true
	}
	return false
}

// UpdateConfig applies an owner-initiated partial update, validates URL/provider/protocol/ports,
// clears saved control secrets if the control endpoint changes or downgrades TLS, and invalidates cache.
func (g *Guard) UpdateConfig(ctx context.Context, patch ConfigPatch) (Config, error) {
	current, _, err := g.readConfigAndSecret(ctx)
	if err != nil {
		return Config{}, err
	}
	updates := map[string]any{}

	if patch.KillSwitchEnabled != nil {
		updates["kill_switch_enabled"] = *patch.KillSwitchEnabled
	}
	if patch.FailClosedOnProbeError != nil {
		updates["fail_closed_on_probe_error"] = *patch.FailClosedOnProbeError
	}

	nextURL := current.GluetunControlURL
	if patch.GluetunControlURL != nil {
		raw := strings.TrimSpace(*patch.GluetunControlURL)
		if raw == "" {
			nextURL = ""
			updates["gluetun_control_url"] = ""
		} else {
			norm, err := NormalizeControlURL(raw)
			if err != nil {
				return Config{}, err
			}
			nextURL = norm
			updates["gluetun_control_url"] = norm
		}
		// A status seen at the old address says nothing about the new one.
		if nextURL != current.GluetunControlURL {
			updates["last_status"] = "unknown"
			updates["last_public_ip"] = ""
			updates["last_checked_at"] = ""
		}
		// Never leak an existing Gluetun API key to a different endpoint or over a TLS downgrade.
		if controlURLRequiresSecretClear(current.GluetunControlURL, nextURL) && patch.GluetunAPIKey == nil {
			updates["gluetun_api_key"] = ""
		}
	}

	if patch.GluetunAuth != nil {
		mode := strings.ToLower(strings.TrimSpace(*patch.GluetunAuth))
		if mode == "" {
			mode = "none"
		}
		switch mode {
		case "none", "apikey", "basic":
			updates["gluetun_auth"] = mode
		default:
			return Config{}, errors.New("gluetun_auth must be one of: none, apikey, basic")
		}
	}
	if patch.GluetunUsername != nil {
		u := strings.TrimSpace(*patch.GluetunUsername)
		if len(u) > 128 {
			return Config{}, errors.New("gluetun_username is too long")
		}
		updates["gluetun_username"] = u
	}
	if patch.GluetunAPIKey != nil {
		k := strings.TrimSpace(*patch.GluetunAPIKey)
		if len(k) > 512 {
			return Config{}, errors.New("gluetun_api_key is too long")
		}
		updates["gluetun_api_key"] = g.db.EncryptSecret("vpn.gluetun_api_key", k)
	}

	nextProvider := current.Provider
	if patch.Provider != nil {
		p := strings.ToLower(strings.TrimSpace(*patch.Provider))
		if p != "" {
			if _, ok := FindPreset(p); !ok {
				return Config{}, fmt.Errorf("unknown VPN provider %q", p)
			}
		}
		nextProvider = p
		updates["provider"] = p
	}

	nextProto := current.VPNType
	if patch.VPNType != nil {
		vt := strings.ToLower(strings.TrimSpace(*patch.VPNType))
		if vt != "" && vt != "wireguard" && vt != "openvpn" {
			return Config{}, errors.New("vpn_type must be wireguard or openvpn")
		}
		nextProto = vt
		updates["vpn_type"] = vt
	}

	nextPF := current.PortForwarding
	if patch.PortForwarding != nil {
		nextPF = *patch.PortForwarding
		updates["port_forwarding"] = nextPF
	}

	if patch.StaticForwardedPort != nil {
		sp := *patch.StaticForwardedPort
		if sp != 0 && (sp < 1024 || sp > 65535) {
			return Config{}, errors.New("static_forwarded_port must be 0 or between 1024 and 65535")
		}
		updates["static_forwarded_port"] = sp
	}

	if patch.ServerCountries != nil {
		c := strings.TrimSpace(*patch.ServerCountries)
		if len(c) > 200 || strings.ContainsAny(c, "\r\n$") {
			return Config{}, errors.New("server_countries contains invalid characters")
		}
		updates["server_countries"] = c
	}
	if patch.ServerRegions != nil {
		r := strings.TrimSpace(*patch.ServerRegions)
		if len(r) > 200 || strings.ContainsAny(r, "\r\n$") {
			return Config{}, errors.New("server_regions contains invalid characters")
		}
		updates["server_regions"] = r
	}

	// Cross-validate provider against protocol, region & port forwarding capabilities.
	if nextProvider != "" {
		if preset, ok := FindPreset(nextProvider); ok {
			if nextProto == "" && len(preset.Protocols) > 0 {
				nextProto = preset.Protocols[0]
				updates["vpn_type"] = nextProto
			} else if nextProto != "" && !preset.SupportsProtocol(nextProto) {
				// Auto-reset stale protocol when user switches provider without specifying vpn_type.
				if patch.Provider != nil && patch.VPNType == nil && len(preset.Protocols) > 0 {
					nextProto = preset.Protocols[0]
					updates["vpn_type"] = nextProto
				} else {
					return Config{}, fmt.Errorf("%s does not support %s in Gluetun (supported: %s)", preset.Name, nextProto, strings.Join(preset.Protocols, ", "))
				}
			}
			if preset.PortForward == "none" && nextPF {
				updates["port_forwarding"] = false
			}
			// Clear the unused region variable so Gluetun configs stay clean when switching providers (e.g. ProtonVPN <-> PIA).
			if preset.RegionVar == "SERVER_REGIONS" {
				updates["server_countries"] = ""
			} else if preset.RegionVar == "SERVER_COUNTRIES" {
				updates["server_regions"] = ""
			}
		}
	}

	if nextURL != current.GluetunControlURL {
		// Let a check of the old address finish first so it cannot save its result afterwards.
		g.probeMu.Lock()
		defer g.probeMu.Unlock()
	}
	if len(updates) > 0 && g.db != nil {
		nowStr := g.now().UTC().Format(time.RFC3339)
		if err := g.db.WriteMain(ctx, func(tx *sql.Tx) error {
			for k, v := range updates {
				b, _ := json.Marshal(v)
				if _, err := tx.ExecContext(ctx,
					"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?) "+
						"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at",
					SettingsNamespace, k, string(b), nowStr,
				); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return Config{}, err
		}
	}

	g.Invalidate()
	if nextURL != current.GluetunControlURL {
		g.mu.Lock()
		g.live, g.route = liveStatus{}, routeVerdict{}
		g.lastSavedState, g.lastPersisted = "", time.Time{}
		g.mu.Unlock()
	}
	if patch.PortForwarding != nil || patch.StaticForwardedPort != nil || patch.GluetunControlURL != nil {
		g.ResetLastForwardedPort()
		g.mu.Lock()
		g.watchedPort = 0
		g.mu.Unlock()
	}
	cfg := g.GetConfig(ctx)
	if g.bus != nil {
		_, _ = g.bus.Publish(ctx, "vpn.config_updated", map[string]any{
			"kill_switch_enabled":        cfg.KillSwitchEnabled,
			"fail_closed_on_probe_error": cfg.FailClosedOnProbeError,
			"has_control_url":            cfg.GluetunControlURL != "",
			"provider":                   cfg.Provider,
			"vpn_type":                   cfg.VPNType,
			"gluetun_auth":               cfg.GluetunAuth,
		}, "vpn", "config")
	}
	return cfg, nil
}

// RecordProbeResult persists last_status/last_public_ip/last_checked_at (rate-limited unless forced).
// Safe to call without holding g.mu; acquires g.mu only around in-memory timestamp checks/updates.
func (g *Guard) RecordProbeResult(ctx context.Context, status, publicIP string, force bool) {
	if g.db == nil {
		return
	}
	g.mu.Lock()
	now := g.now().UTC()
	if !force {
		if status == g.lastSavedState && !g.lastPersisted.IsZero() && now.Sub(g.lastPersisted) < statusPersistEvery {
			g.mu.Unlock()
			return
		}
	}
	g.mu.Unlock()

	nowStr := now.Format(time.RFC3339)
	vals := map[string]string{
		"last_status":     status,
		"last_public_ip":  publicIP,
		"last_checked_at": nowStr,
	}
	if err := g.db.WriteMain(ctx, func(tx *sql.Tx) error {
		for k, v := range vals {
			b, _ := json.Marshal(v)
			_, err := tx.ExecContext(ctx,
				"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?) "+
					"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at",
				SettingsNamespace, k, string(b), nowStr,
			)
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		slog.Warn("vpn guard: failed to persist probe status", "status", status, "err", err)
	} else {
		g.mu.Lock()
		g.lastPersisted = now
		g.lastSavedState = status
		g.mu.Unlock()
	}
}

// ProbeAndRecord runs an explicit live Gluetun probe (used by POST /api/v1/vpn/gluetun/probe).
// When probing the currently saved GluetunControlURL, it persists last_* metadata and returns Saved=true.
// When probing an unsaved/temporary URL, it does NOT overwrite persisted status (Saved=false).
func (g *Guard) ProbeAndRecord(ctx context.Context, controlURL string, authOverride *ControlAuth) (GluetunStatus, error) {
	cfg, savedSecret, err := g.readConfigAndSecret(ctx)
	if err != nil {
		return GluetunStatus{}, err
	}
	target := strings.TrimSpace(controlURL)
	if target == "" {
		target = cfg.GluetunControlURL
	}
	normTarget, err := NormalizeControlURL(target)
	if err != nil {
		return GluetunStatus{}, err
	}

	isSavedURL := cfg.GluetunControlURL != "" && normTarget == cfg.GluetunControlURL
	auth := ControlAuth{
		Mode:     cfg.GluetunAuth,
		Username: cfg.GluetunUsername,
		Secret:   savedSecret,
	}
	if !isSavedURL {
		// Never automatically forward a saved secret to a different, unsaved host!
		auth = ControlAuth{Mode: "none"}
	}
	if authOverride != nil {
		auth.Mode = strings.ToLower(strings.TrimSpace(authOverride.Mode))
		if auth.Mode == "" {
			auth.Mode = "none"
		}
		auth.Username = strings.TrimSpace(authOverride.Username)
		if authOverride.Secret != "" {
			auth.Secret = authOverride.Secret
		} else if isSavedURL && auth.Mode == cfg.GluetunAuth {
			auth.Secret = savedSecret
		} else {
			auth.Secret = ""
		}
	}

	g.mu.Lock()
	probeFn := g.probe
	g.mu.Unlock()

	if isSavedURL {
		g.probeMu.Lock()
		defer g.probeMu.Unlock()
	}

	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	st, err := probeFn(probeCtx, normTarget, auth)
	cancel()
	st.Saved = isSavedURL

	if isSavedURL {
		g.Invalidate()
		if err != nil {
			statusStr := "unreachable"
			switch {
			case errors.Is(err, ErrAuthFailed):
				statusStr = "auth_failed"
			case errors.Is(err, ErrRedirect):
				statusStr = "redirect_blocked"
			case errors.Is(err, ErrUnexpectedHTTP):
				statusStr = "unknown"
			}
			g.RecordProbeResult(context.WithoutCancel(ctx), statusStr, "", true)
			g.noteLive(normTarget, statusStr, "")
			return st, err
		}
		statusStr := "disconnected"
		if cfg.KillSwitchEnabled && st.StatusRouteMissing {
			statusStr = "unknown"
		} else if st.Connected {
			statusStr = "connected"
		}
		g.RecordProbeResult(context.WithoutCancel(ctx), statusStr, st.PublicIP, true)
		g.noteLive(normTarget, statusStr, st.PublicIP)
		if statusStr == "connected" {
			g.mu.Lock()
			g.maybeNotifyForwardedPortLocked(ctx, cfg, st.ForwardedPort)
			g.mu.Unlock()
		}
	}
	return st, err
}

// CheckTorrent implements downloads.TorrentGate. It blocks torrent grabs whenever the Kill-Switch
// is enabled and the VPN tunnel is not verified healthy (subject to fail_closed_on_probe_error).
// Fails closed if the VPN configuration cannot be read from SQLite.
func (g *Guard) CheckTorrent(ctx context.Context, source, release string) error {
	cfg, savedSecret, err := g.readConfigAndSecret(ctx)
	if err != nil {
		reason := "unable to read VPN kill-switch configuration (failing closed)"
		return &downloads.GateError{Status: "error", Reason: reason}
	}
	if !cfg.KillSwitchEnabled {
		return nil
	}

	trimRel := release
	if r := []rune(trimRel); len(r) > 120 {
		trimRel = string(r[:120])
	}

	if strings.TrimSpace(cfg.GluetunControlURL) == "" {
		reason := "kill switch enabled but no Gluetun control URL is configured"
		g.publishBlocked(ctx, source, trimRel, "unconfigured", reason)
		return &downloads.GateError{Status: "unconfigured", Reason: reason}
	}

	cachedDecision := func() (Decision, bool) {
		g.mu.Lock()
		defer g.mu.Unlock()
		now := g.now()
		if g.hasCache && g.cachedURL == cfg.GluetunControlURL {
			ttl := unhealthyCacheTTL
			if g.cached.Allowed && g.cached.Status == "connected" {
				ttl = healthyCacheTTL
			}
			if now.Sub(g.cachedAt) < ttl {
				return g.cached, true
			}
		}
		return Decision{}, false
	}
	if dec, ok := cachedDecision(); ok {
		return g.applyDecision(ctx, cfg, dec, source, trimRel)
	}

	// Single-flight live probe: coalesce concurrent torrent grabs onto one Gluetun HTTP check
	// without holding g.mu across network I/O or DB writes (so Invalidate/config updates never block).
	g.probeMu.Lock()
	defer g.probeMu.Unlock()

	if dec, ok := cachedDecision(); ok {
		return g.applyDecision(ctx, cfg, dec, source, trimRel)
	}

	g.mu.Lock()
	probeFn := g.probe
	g.mu.Unlock()

	auth := ControlAuth{
		Mode:     cfg.GluetunAuth,
		Username: cfg.GluetunUsername,
		Secret:   savedSecret,
	}

	// Run live probe with detached context so a cancelled HTTP caller cannot poison the kill-switch cache.
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	st, err := probeFn(probeCtx, cfg.GluetunControlURL, auth)
	cancel()

	var dec Decision
	var persistStatus, persistIP string
	var notifyRecovered bool
	if err != nil {
		// The raw error names the control address, so the reason is a fixed sentence.
		stLabel, reason := "unreachable", "Vibarr could not reach Gluetun to check the VPN; make sure Gluetun is running and the control URL in Settings → VPN is right"
		switch {
		case errors.Is(err, ErrAuthFailed):
			stLabel, reason = "auth_failed", "Gluetun refused Vibarr's sign-in; check the Gluetun API key or password in Settings → VPN"
		case errors.Is(err, ErrRedirect):
			stLabel, reason = "redirect_blocked", "Gluetun's control URL answered with a redirect, which Vibarr does not follow; check the control URL in Settings → VPN"
		case errors.Is(err, ErrUnexpectedHTTP):
			stLabel, reason = "unknown", "Gluetun gave an unexpected answer, so the VPN could not be checked; check the control URL in Settings → VPN"
		}
		dec = Decision{
			Allowed: false,
			Status:  stLabel,
			Reason:  reason,
		}
		persistStatus = stLabel
	} else if st.StatusRouteMissing {
		dec = Decision{
			Allowed:  false,
			Status:   "unknown",
			Reason:   "Gluetun did not expose /v1/vpn/status; enable the VPN status route to verify the kill switch",
			PublicIP: st.PublicIP,
		}
		persistStatus = "unknown"
		persistIP = st.PublicIP
	} else if st.Connected {
		dec = Decision{
			Allowed:  true,
			Status:   "connected",
			Reason:   st.Detail,
			PublicIP: st.PublicIP,
		}
		persistStatus = "connected"
		persistIP = st.PublicIP
	} else {
		dec = Decision{
			Allowed: false,
			Status:  "disconnected",
			Reason:  st.Detail,
		}
		persistStatus = "disconnected"
	}

	g.RecordProbeResult(ctx, persistStatus, persistIP, false)
	g.noteLive(cfg.GluetunControlURL, persistStatus, persistIP)

	g.mu.Lock()
	if err == nil && dec.Allowed {
		notifyRecovered = g.lastBlockStatus != ""
		g.lastBlockStatus = ""
		g.suppressedBlocks = 0
		g.maybeNotifyForwardedPortLocked(ctx, cfg, st.ForwardedPort)
	}
	g.hasCache = true
	g.cached = dec
	g.cachedURL = cfg.GluetunControlURL
	g.cachedAt = g.now()
	g.mu.Unlock()

	if notifyRecovered && g.bus != nil {
		ip, country := st.PublicIP, st.Country
		g.launchCallback(func(cbCtx context.Context) {
			_, _ = g.bus.Publish(cbCtx, "vpn.recovered", map[string]any{
				"public_ip": ip,
				"country":   country,
			}, "vpn", "kill_switch")
		})
	}

	return g.applyDecision(ctx, cfg, dec, source, trimRel)
}

func (g *Guard) applyDecision(ctx context.Context, cfg Config, dec Decision, source, trimRel string) error {
	if dec.Allowed {
		return nil
	}
	// auth_failed always fails closed so misconfigured Gluetun credentials cannot silently bypass the kill switch.
	if dec.Status == "unreachable" && !cfg.FailClosedOnProbeError {
		if g.bus != nil {
			_, _ = g.bus.Publish(ctx, "vpn.kill_switch_bypassed_fail_open", map[string]any{
				"source":   source,
				"protocol": "torrent",
				"release":  trimRel,
				"reason":   dec.Reason,
			}, "vpn", "kill_switch")
		}
		return nil
	}
	g.publishBlocked(ctx, source, trimRel, dec.Status, dec.Reason)
	return &downloads.GateError{Status: dec.Status, Reason: dec.Reason}
}

func (g *Guard) publishBlocked(ctx context.Context, source, release, status, reason string) {
	slog.Warn("vpn kill switch blocked torrent grab", "source", source, "status", status, "reason", reason)
	if g.bus == nil {
		return
	}
	// Rate-limit webhook/event bursts during VPN outages: notify on status change or once every 15 minutes.
	g.mu.Lock()
	now := g.now()
	if g.lastBlockStatus == status && !g.lastBlockNotifyAt.IsZero() && now.Sub(g.lastBlockNotifyAt) < 15*time.Minute {
		g.suppressedBlocks++
		g.mu.Unlock()
		return
	}
	suppressed := g.suppressedBlocks
	g.suppressedBlocks = 0
	g.lastBlockStatus = status
	g.lastBlockNotifyAt = now
	g.mu.Unlock()

	payload := map[string]any{
		"source":   source,
		"protocol": "torrent",
		"release":  release,
		"status":   status,
		"reason":   reason,
	}
	if suppressed > 0 {
		payload["suppressed_count"] = suppressed
	}
	_, _ = g.bus.Publish(ctx, "vpn.kill_switch_blocked", payload, "vpn", "kill_switch")
}

// TunnelUp reports whether the kill switch is set up, the tunnel was seen connected within two
// check intervals, and Vibarr's own traffic was confirmed to go through it. It fails closed and
// never probes, so it can be asked often; a missing route check is started in the background.
func (g *Guard) TunnelUp(ctx context.Context) (bool, string) {
	cfg, _, err := g.readConfigAndSecret(ctx)
	if err != nil {
		return false, "the VPN settings could not be read"
	}
	if !cfg.KillSwitchEnabled || strings.TrimSpace(cfg.GluetunControlURL) == "" {
		return false, "the VPN kill switch is not set up"
	}
	g.routeWanted.Store(true)
	g.mu.Lock()
	now, maxAge, live, route := g.now(), 2*g.interval, g.live, g.route
	g.mu.Unlock()

	status, ip, at := live.status, live.ip, live.at
	if live.url != cfg.GluetunControlURL || at.IsZero() {
		status, ip, at = cfg.LastStatus, cfg.LastPublicIP, time.Time{}
		if t, perr := time.Parse(time.RFC3339, cfg.LastCheckedAt); perr == nil {
			at = t
		}
	}
	switch {
	case at.IsZero():
		g.kickRecheck()
		return false, "the VPN has not been checked yet"
	case now.Sub(at) > maxAge:
		g.kickRecheck()
		return false, "the VPN status is out of date (last checked " + now.Sub(at).Truncate(time.Second).String() + " ago)"
	case status != "connected":
		return false, plainStatus(status)
	case route.at.IsZero() || route.gluetunIP != ip || now.Sub(route.at) > egressRecheckEvery+maxAge:
		g.kickRecheck()
		return false, reasonRouteUnchecked
	case !route.ok:
		return false, route.reason
	}
	return true, ""
}

// KillSwitchOn reports whether the kill switch is on. Settings that cannot be read count as on.
func (g *Guard) KillSwitchOn(ctx context.Context) bool {
	cfg, _, err := g.readConfigAndSecret(ctx)
	return err != nil || cfg.KillSwitchEnabled
}

// plainStatus says in plain words why a tunnel status other than connected holds traffic back.
func plainStatus(status string) string {
	switch status {
	case "disconnected":
		return "the VPN is disconnected"
	case "unreachable":
		return "Vibarr could not reach Gluetun to check the VPN"
	case "auth_failed":
		return "Gluetun refused Vibarr's sign-in (check the Gluetun API key or password in Settings → VPN)"
	case "redirect_blocked":
		return "Gluetun's control URL answered with a redirect (check the control URL in Settings → VPN)"
	}
	return "Gluetun did not report whether the VPN is running"
}

// kickRecheck runs one Recheck in the background unless one is already on its way.
func (g *Guard) kickRecheck() {
	if !g.kicking.CompareAndSwap(false, true) {
		return
	}
	if !g.launchCallback(func(ctx context.Context) {
		defer g.kicking.Store(false)
		g.Recheck(ctx)
	}) {
		g.kicking.Store(false)
	}
}

// PublicHealthSummary returns non-sensitive Kill-Switch status safe for any authenticated member.
func (g *Guard) PublicHealthSummary(ctx context.Context) map[string]any {
	cfg := g.GetConfig(ctx)
	return map[string]any{
		"kill_switch_enabled": cfg.KillSwitchEnabled,
		"healthy":             !cfg.KillSwitchEnabled || cfg.LastStatus == "connected",
		"status":              cfg.LastStatus,
		"provider":            cfg.Provider,
	}
}

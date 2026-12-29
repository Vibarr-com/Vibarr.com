package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/ondemand"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/torrent"
)

// ExternalCoolOffPolicy configures automatic cool-off penalties for external (non-private) client IPs.
type ExternalCoolOffPolicy struct {
	Enabled        bool `json:"enabled"`
	MaxRequestsMin int  `json:"max_requests_per_min"` // 5..120 (default 20)
	CoolOffSeconds int  `json:"cooloff_seconds"`      // 30..1800 (default 60; escalates 1x -> 5x -> 15x)
}

func defaultExternalCoolOffPolicy() ExternalCoolOffPolicy {
	return ExternalCoolOffPolicy{
		Enabled:        true,
		MaxRequestsMin: 20,
		CoolOffSeconds: 60,
	}
}

func (p *ExternalCoolOffPolicy) normalize() error {
	if p.MaxRequestsMin == 0 {
		p.MaxRequestsMin = 20
	}
	if p.MaxRequestsMin < 5 || p.MaxRequestsMin > 120 {
		return errors.New("max_requests_per_min must be between 5 and 120")
	}
	if p.CoolOffSeconds == 0 {
		p.CoolOffSeconds = 60
	}
	if p.CoolOffSeconds < 30 || p.CoolOffSeconds > 1800 {
		return errors.New("cooloff_seconds must be between 30 and 1800")
	}
	return nil
}

// publicIPCoolOff applies progressive cool-off timeouts to non-private (external/public) client IPs
// that trigger burst errors, probes, or rapid stream attempts, while never throttling private LAN users.
type publicIPCoolOff struct {
	mu      sync.Mutex
	policy  ExternalCoolOffPolicy
	entries map[string]*coolOffEntry
}

type coolOffEntry struct {
	windowStart time.Time
	hits        int // ordinary requests in this window
	faults      int // requests for sessions that do not exist, in this window
	strikes     int
	blockedTill time.Time
}

const (
	coolOffFaultsPerMin = 6
	// An address that stays unblocked this long starts again at the shortest cool-off.
	coolOffStrikeMemory = time.Hour
)

func newPublicIPCoolOff() *publicIPCoolOff {
	return &publicIPCoolOff{
		policy:  defaultExternalCoolOffPolicy(),
		entries: map[string]*coolOffEntry{},
	}
}

func (c *publicIPCoolOff) SetPolicy(p ExternalCoolOffPolicy) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.policy = p
	c.mu.Unlock()
}

func (c *publicIPCoolOff) Policy() ExternalCoolOffPolicy {
	if c == nil {
		return defaultExternalCoolOffPolicy()
	}
	c.mu.Lock()
	p := c.policy
	c.mu.Unlock()
	return p
}

func (c *publicIPCoolOff) ActiveBlockedCount() int {
	if c == nil {
		return 0
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, ent := range c.entries {
		if now.Before(ent.blockedTill) {
			n++
		}
	}
	return n
}

func isPrivateOrLoopbackIP(raw string) bool {
	s := strings.Trim(strings.TrimSpace(raw), "[]")
	if i := strings.IndexByte(s, '%'); i >= 0 {
		s = s[:i]
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsLinkLocalUnicast() {
		return true
	}
	// Behind a container's published port every outside visitor arrives from the bridge gateway,
	// so never exempt the local subnet gateway from external cool-off protection.
	return addr.IsPrivate() && !isLocalSubnetGateway(addr)
}

func coolOffBucketKey(raw string) string {
	s := strings.Trim(strings.TrimSpace(raw), "[]")
	if i := strings.IndexByte(s, '%'); i >= 0 {
		s = s[:i]
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return raw
	}
	addr = addr.Unmap()
	if addr.Is6() {
		if pfx, perr := addr.Prefix(64); perr == nil {
			return pfx.String()
		}
	}
	return addr.String()
}

// Check returns (allowed, retryAfterSeconds) for clientIP. Private/LAN IPs are always allowed.
func (c *publicIPCoolOff) Check(clientIP string, maxPerMin int) (bool, int) {
	return c.count(clientIP, maxPerMin, false)
}

func (c *publicIPCoolOff) count(clientIP string, maxPerMin int, fault bool) (bool, int) {
	if c == nil || clientIP == "" || isPrivateOrLoopbackIP(clientIP) {
		return true, 0
	}
	bucketKey := coolOffBucketKey(clientIP)
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.policy.Enabled {
		return true, 0
	}
	limit := c.policy.MaxRequestsMin
	if maxPerMin > 0 && maxPerMin < limit {
		limit = maxPerMin
	}
	baseSec := c.policy.CoolOffSeconds
	if baseSec < 30 {
		baseSec = 60
	}
	if len(c.entries) > 2048 {
		for k, v := range c.entries {
			if now.After(v.blockedTill) && now.Sub(v.windowStart) > 15*time.Minute {
				delete(c.entries, k)
			}
		}
		// Hard ceiling against distinct-IP floods within the 15-minute window: evict oldest
		// unblocked entries first so actively blocked IPs keep their cool-off penalty.
		for len(c.entries) >= 4096 {
			var dropKey string
			var oldest time.Time
			foundUnblocked := false
			for k, v := range c.entries {
				unblocked := !now.Before(v.blockedTill)
				if dropKey == "" || (unblocked && !foundUnblocked) || (unblocked == foundUnblocked && v.windowStart.Before(oldest)) {
					dropKey = k
					oldest = v.windowStart
					foundUnblocked = unblocked
				}
			}
			if dropKey == "" {
				break
			}
			delete(c.entries, dropKey)
		}
	}
	ent := c.entries[bucketKey]
	if ent == nil {
		ent = &coolOffEntry{windowStart: now}
		c.entries[bucketKey] = ent
	}
	if now.Before(ent.blockedTill) {
		sec := int(math.Ceil(time.Until(ent.blockedTill).Seconds()))
		if sec < 1 {
			sec = 1
		}
		return false, sec
	}
	if ent.strikes > 0 && now.Sub(ent.blockedTill) > coolOffStrikeMemory {
		ent.strikes = 0
	}
	if now.Sub(ent.windowStart) > time.Minute {
		ent.windowStart, ent.hits, ent.faults = now, 0, 0
	}
	n := &ent.hits
	if fault {
		n = &ent.faults
	}
	*n++
	if *n > limit {
		ent.strikes++
		mult := 1
		if ent.strikes == 2 {
			mult = 5
		} else if ent.strikes >= 3 {
			mult = 15
		}
		dur := min(time.Duration(baseSec*mult)*time.Second, 30*time.Minute)
		ent.blockedTill = now.Add(dur)
		// Counting starts afresh when the block ends.
		ent.windowStart, ent.hits, ent.faults = ent.blockedTill, 0, 0
		return false, int(dur.Seconds())
	}
	return true, 0
}

// RecordFault penalizes a non-private IP on suspicious invalid-session / unauthorized probing.
func (c *publicIPCoolOff) RecordFault(clientIP string) {
	if c == nil || clientIP == "" || isPrivateOrLoopbackIP(clientIP) {
		return
	}
	_, _ = c.count(clientIP, coolOffFaultsPerMin, true)
}

func (s *Server) requestClientIP(r *http.Request) string {
	if s.hosting != nil {
		if addr := s.hosting.clientIP(r); addr.IsValid() {
			return addr.Unmap().String()
		}
	}
	return s.passkeyClientIP(r)
}

func (s *Server) loadExternalCoolOffPolicy(ctx context.Context) ExternalCoolOffPolicy {
	p := defaultExternalCoolOffPolicy()
	if s.db != nil && s.db.Main != nil {
		var raw string
		if err := s.db.ReadMain().QueryRowContext(ctx,
			"SELECT value_json FROM settings WHERE namespace = 'security' AND key = 'external_cooloff'",
		).Scan(&raw); err == nil {
			var saved ExternalCoolOffPolicy
			if json.Unmarshal([]byte(raw), &saved) == nil && saved.normalize() == nil {
				p = saved
			}
		}
	}
	return p
}

func (s *Server) checkOnDemandCoolOff(w http.ResponseWriter, r *http.Request, maxPerMin int) bool {
	ip := s.requestClientIP(r)
	ok, retry := s.ondemandCoolOff.Check(ip, maxPerMin)
	if !ok {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many requests from external IP; cooling off for %ds", retry))
		return false
	}
	return true
}

func (s *Server) initOnDemandManager() {
	if s.ondemandCoolOff != nil {
		s.ondemandCoolOff.SetPolicy(s.loadExternalCoolOffPolicy(context.Background()))
	}
	mgr, err := ondemand.NewManager(ondemand.ManagerDeps{
		DB: s.db,
		ResolveCacheRoot: func() string {
			return s.downloads.ResolveStagingDir(context.Background())
		},
		CheckVPN: func(ctx context.Context) ondemand.VPNStatusSnapshot {
			if s.vpnGuard == nil {
				return ondemand.VPNStatusSnapshot{Status: "unconfigured"}
			}
			cfg := s.vpnGuard.GetConfig(ctx)
			up, reason := s.vpnGuard.TunnelUp(ctx)
			status := strings.TrimSpace(cfg.LastStatus)
			if up {
				status = "connected"
			} else if status == "" || status == "connected" {
				if strings.TrimSpace(cfg.GluetunControlURL) == "" {
					status = "unconfigured"
				} else {
					status = "disconnected"
				}
			}
			return ondemand.VPNStatusSnapshot{
				Connected:         up,
				KillSwitchEnabled: cfg.KillSwitchEnabled,
				Status:            status,
				PublicIP:          cfg.LastPublicIP,
				Country:           cfg.ServerCountries,
				Reason:            reason,
			}
		},
		FetchRemoteBlob: func(ctx context.Context, protocol, rawURL string) ([]byte, string, error) {
			proto := strings.ToLower(strings.TrimSpace(protocol))
			if proto != "usenet" && proto != "torrent" {
				proto = "torrent"
				if strings.Contains(strings.ToLower(rawURL), "nzb") {
					proto = "usenet"
				}
			}
			return s.downloads.FetchReleaseBytes(ctx, proto, rawURL)
		},
		UsenetFetcher: func(ctx context.Context) (ondemand.ArticleFetcher, error) {
			pools, err := s.downloads.OpenUsenetStreamPools(ctx, 10)
			if err != nil {
				return nil, err
			}
			return ondemand.NewPoolChainFetcher(pools, 6), nil
		},
		PromoteTorrent: func(ctx context.Context, src ondemand.StreamSource, mi *torrent.MetaInfo, readPiece func(idx int) ([]byte, bool)) (int64, error) {
			return s.downloads.KeepTorrentStream(downloads.WithGrabSource(ctx, "ondemand"), keptStream(src), mi, readPiece)
		},
		PromoteUsenet: func(ctx context.Context, src ondemand.StreamSource, nzbData []byte) (int64, error) {
			if len(nzbData) == 0 {
				var err error
				nzbData, _, err = s.downloads.FetchReleaseBytes(ctx, "usenet", src.SourceURI)
				if err != nil {
					return 0, err
				}
			}
			return s.downloads.KeepUsenetStream(ctx, keptStream(src), nzbData)
		},
	})
	if err != nil {
		slog.Warn("failed to start on-demand stream manager", "err", err)
		return
	}
	s.ondemand = mgr
	if s.vpnGuard != nil {
		s.vpnGuard.SetActivityCheck(func() bool {
			return s.downloads.BuiltInTorrentActive() || (s.ondemand != nil && s.ondemand.HasActiveTorrentSession())
		})
	}
}

// ShutdownOnDemand closes active on-demand streaming sessions and cleans up rolling caches.
func (s *Server) ShutdownOnDemand() {
	if s.ondemand != nil {
		s.ondemand.Shutdown()
	}
}

func (s *Server) registerOnDemandRoutes() {
	s.handleOwner("GET /api/v1/security/external-cooloff", s.handleGetExternalCoolOff)
	s.handleOwner("PUT /api/v1/security/external-cooloff", s.handlePutExternalCoolOff)
	s.handleOwner("GET /api/v1/ondemand/settings", s.handleGetOnDemandSettings)
	s.handleOwner("PUT /api/v1/ondemand/settings", s.handlePutOnDemandSettings)
	s.handleAuth("GET /api/v1/ondemand/status", s.handleGetOnDemandStatus)
	s.handleAuth("POST /api/v1/ondemand/vpn-warning-pref", s.handleSetOnDemandVPNWarnPref)
	s.handleAuth("GET /api/v1/ondemand/sources", s.handleListOnDemandSources)
	s.handleAuth("POST /api/v1/ondemand/discover", s.handleDiscoverOnDemandSources)
	s.handleAuth("POST /api/v1/ondemand/auto-play", s.handleOnDemandAutoPlay)
	s.handleOwner("POST /api/v1/ondemand/sources", s.handleSaveOnDemandSource)
	s.handleAuth("POST /api/v1/ondemand/sources/{id}/probe", s.handleProbeOnDemandSource)
	s.handleOwner("DELETE /api/v1/ondemand/sources/{id}", s.handleDeleteOnDemandSource)
	s.handleAuth("POST /api/v1/ondemand/play", s.handleOnDemandPlay)
	s.handleAuth("POST /api/v1/ondemand/sessions/{id}/keepalive", s.handleOnDemandKeepalive)
	s.handleAuth("POST /api/v1/ondemand/sessions/{id}/seek", s.handleOnDemandSeek)
	s.handleAuth("POST /api/v1/ondemand/sessions/{id}/failover", s.handleOnDemandFailover)
	s.handleOwner("POST /api/v1/ondemand/sessions/{id}/keep", s.handleOnDemandKeep)
	s.handleAuth("GET /api/v1/ondemand/sessions/{id}/stream", s.handleOnDemandDirectStream)
	s.handleAuth("GET /api/v1/ondemand/sessions/{id}/fmp4", s.handleOnDemandFMP4Stream)
	s.handleAuth("DELETE /api/v1/ondemand/sessions/{id}", s.handleOnDemandStop)
}

func (s *Server) handleGetExternalCoolOff(w http.ResponseWriter, r *http.Request) {
	p := s.loadExternalCoolOffPolicy(r.Context())
	if s.ondemandCoolOff != nil {
		s.ondemandCoolOff.SetPolicy(p)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"policy":         p,
		"active_blocked": s.ondemandCoolOff.ActiveBlockedCount(),
	})
}

func (s *Server) handlePutExternalCoolOff(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	p := s.loadExternalCoolOffPolicy(r.Context())
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid cool-off settings")
		return
	}
	if err := p.normalize(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	b, _ := json.Marshal(p)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(r.Context(), `
			INSERT INTO settings (namespace, key, value_json, updated_at)
			VALUES ('security', 'external_cooloff', ?, ?)
			ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
		`, string(b), now)
		return err
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "could not save cool-off settings")
		return
	}
	if s.ondemandCoolOff != nil {
		s.ondemandCoolOff.SetPolicy(p)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"policy":         p,
		"active_blocked": s.ondemandCoolOff.ActiveBlockedCount(),
	})
}

func (s *Server) handleGetOnDemandSettings(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	cfg := s.ondemand.Config(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"config":          cfg,
		"vpn":             s.ondemand.VPNStatus(r.Context()),
		"active_sessions": s.ondemand.ListSessions(r.Context(), 0, true),
	})
}

func (s *Server) handlePutOnDemandSettings(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	cfg := s.ondemand.Config(r.Context())
	prevMode := cfg.DeliveryMode
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		writeError(w, http.StatusBadRequest, "invalid on-demand settings")
		return
	}
	saved, err := s.ondemand.SaveConfig(r.Context(), cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Mirror delivery_mode into general settings so Setup Wizard & UI shell stay in lockstep.
	_ = s.syncGeneralSetting(r.Context(), "delivery_mode", saved.DeliveryMode)
	if !saved.Enabled() {
		s.ondemand.StopAllSessions()
	}
	if prevMode != saved.DeliveryMode {
		slog.Info("delivery_mode updated", "from", prevMode, "to", saved.DeliveryMode, "endpoint", "ondemand_settings")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"config":          saved,
		"vpn":             s.ondemand.VPNStatus(r.Context()),
		"active_sessions": s.ondemand.ListSessions(r.Context(), 0, true),
	})
}

func (s *Server) syncGeneralSetting(ctx context.Context, key string, val any) error {
	b, err := json.Marshal(val)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO settings (namespace, key, value_json, updated_at)
			VALUES ('general', ?, ?, ?)
			ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
		`, key, string(b), now)
		return err
	})
}

func (s *Server) handleGetOnDemandStatus(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	cfg := s.ondemand.Config(r.Context())
	isOwner := hasOwnerPrivilege(user)
	canStream := cfg.Enabled() && (isOwner || (user != nil && user.CanStreamOnDemand))
	vpn := s.ondemand.VPNStatus(r.Context())
	if !isOwner {
		vpn.PublicIP = "" // never expose host/tunnel IP to non-owner viewers
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"delivery_mode":        cfg.DeliveryMode,
		"enabled":              cfg.Enabled(),
		"can_stream_ondemand":  canStream,
		"vpn_warn_dismissed":   user != nil && user.OnDemandVPNWarnDismissed,
		"prewarm_next_episode": cfg.PrewarmNextEpisode,
		"auto_failover":        cfg.AutoFailover,
		"stream_quality":       cfg.StreamQuality,
		"auto_play_best":       cfg.AutoPlayBestEnabled(),
		"vpn":                  vpn,
		"active_sessions":      s.ondemand.ListSessions(r.Context(), user.ID, isOwner),
	})
}

func (s *Server) handleSetOnDemandVPNWarnPref(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	if user == nil || user.ID <= 0 {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		Dismissed bool `json:"dismissed"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if err := s.auth.SetOnDemandVPNWarnDismissed(r.Context(), user.ID, body.Dismissed); err != nil {
		writeError(w, http.StatusInternalServerError, "could not save VPN warning preference")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"vpn_warn_dismissed": body.Dismissed})
}

func (s *Server) kidCanAccessLibraryTitle(ctx context.Context, user *auth.User, mediaType string, titleID int64) bool {
	if user == nil || user.Role != "kid" {
		return true
	}
	if vis := s.visibleTitleIDs(ctx, user); vis != nil && vis[titleID] {
		return true
	}
	var tmdbID sql.NullInt64
	if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT tmdb_id FROM titles WHERE id = ? AND media_type = ?", titleID, mediaType).Scan(&tmdbID); err != nil || !tmdbID.Valid || tmdbID.Int64 <= 0 {
		return false
	}
	allowed := s.auth.AllowedKeysForKid(ctx, user.ID)
	return allowed[fmt.Sprintf("%s:%d", mediaType, tmdbID.Int64)]
}

type playerOnDemandEpisode struct {
	EpisodeID    int64  `json:"episode_id"`
	Season       int    `json:"season"`
	Episode      int    `json:"episode"`
	Name         string `json:"name"`
	HasLocalFile bool   `json:"has_local_file"`
	SourceCount  int    `json:"source_count"`
	ActiveStream bool   `json:"active_stream"`
}

type playerOnDemandTitle struct {
	TitleID      int64                   `json:"title_id"`
	MediaType    string                  `json:"media_type"`
	Title        string                  `json:"title"`
	Year         int                     `json:"year"`
	PosterURL    string                  `json:"poster_url"`
	Overview     string                  `json:"overview"`
	SourceCount  int                     `json:"source_count"`
	ActiveStream bool                    `json:"active_stream"`
	Episodes     []playerOnDemandEpisode `json:"episodes,omitempty"`
}

// loadOnDemandPlayerCatalogPage returns one page of Library-bound movies and TV shows
// (search, sort, offset, limit) available for Watch on Demand streaming, respecting
// delivery_mode, per-user streaming permission, and Kid allowlists, along with the total
// matching title count for this viewer.
func (s *Server) loadOnDemandPlayerCatalogPage(ctx context.Context, user *auth.User, page watchPage) ([]playerOnDemandTitle, int, string, bool) {
	if s.ondemand == nil || s.db == nil || s.db.Main == nil {
		return []playerOnDemandTitle{}, 0, ondemand.DeliveryModeBoth, false
	}
	cfg := s.ondemand.Config(ctx)
	isOwner := hasOwnerPrivilege(user)
	canStream := cfg.Enabled() && (isOwner || (user != nil && user.CanStreamOnDemand))
	if !canStream {
		return []playerOnDemandTitle{}, 0, cfg.DeliveryMode, false
	}
	// Callers that ask for no page only want the files; the whole catalog can be tens of megabytes.
	if !page.paged {
		return []playerOnDemandTitle{}, 0, cfg.DeliveryMode, true
	}

	var allowedTitleIDs map[int64]bool
	var allowedKidKeys map[string]bool
	if user != nil && user.Role == "kid" {
		allowedTitleIDs = s.visibleTitleIDs(ctx, user)
		allowedKidKeys = s.auth.AllowedKeysForKid(ctx, user.ID)
	}

	// Count live/non-dead saved stream sources per (media_type, title_id, episode_id).
	type srcKey struct {
		mt  string
		tid int64
		eid int64
	}
	srcCounts := map[srcKey]int{}
	titleSrcTotals := map[int64]int{}
	if rows, err := s.db.ReadMain().QueryContext(ctx, `
		SELECT media_type, title_id, episode_id, COUNT(*)
		FROM stream_sources
		WHERE health_status != 'dead'
		GROUP BY media_type, title_id, episode_id`); err == nil {
		for rows.Next() {
			var mt string
			var tid, eid int64
			var cnt int
			if rows.Scan(&mt, &tid, &eid, &cnt) == nil {
				srcCounts[srcKey{mt: mt, tid: tid, eid: eid}] = cnt
				titleSrcTotals[tid] += cnt
			}
		}
		_ = rows.Close()
	}

	// Track currently active on-demand streaming sessions so Watch Library can show a live Streaming indicator.
	activeTitles := map[int64]bool{}
	activeEpisodes := map[int64]bool{}
	var uid int64
	if user != nil {
		uid = user.ID
	}
	for _, sess := range s.ondemand.ListSessions(ctx, uid, isOwner) {
		if sess.TitleID > 0 {
			activeTitles[sess.TitleID] = true
		}
		if sess.EpisodeID > 0 {
			activeEpisodes[sess.EpisodeID] = true
		}
	}

	titles := []playerOnDemandTitle{}
	titleIdx := map[int64]int{}
	isKid := user != nil && user.Role == "kid"
	where := "media_type IN ('movie', 'tv')"
	args := []any{}
	// LIKE folds case for ASCII only, so a search with other letters is matched in Go.
	goSearch := page.query != "" && !isASCIIText(page.query)
	epNameHit := map[int64]bool{}
	if goSearch {
		if rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT title_id, name FROM episodes WHERE COALESCE(name, '') != ''"); err == nil {
			for rows.Next() {
				var tid int64
				var name string
				if rows.Scan(&tid, &name) == nil && strings.Contains(strings.ToLower(name), page.query) {
					epNameHit[tid] = true
				}
			}
			_ = rows.Close()
		}
	}
	if page.query != "" && !goSearch {
		like := likeContains(page.query)
		where += ` AND (title LIKE ? ESCAPE '\' OR EXISTS (SELECT 1 FROM episodes e WHERE e.title_id = titles.id AND e.name LIKE ? ESCAPE '\'))`
		args = append(args, like, like)
	}
	if page.title > 0 {
		where += " AND id = ?"
		args = append(args, page.title)
	}
	order := "title COLLATE NOCASE ASC"
	switch {
	case page.sort == "year" && page.desc:
		order = "year DESC, title COLLATE NOCASE ASC"
	case page.sort == "year":
		order = "year ASC, title COLLATE NOCASE ASC"
	case page.desc:
		order = "title COLLATE NOCASE DESC"
	}
	total := 0
	// A child's picks are filtered in Go, so their page is cut there; everyone else is paged in SQL.
	sqlPaged := !isKid && !goSearch
	limitSQL := ""
	if sqlPaged {
		if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM titles WHERE "+where, args...).Scan(&total); err != nil {
			return titles, 0, cfg.DeliveryMode, true
		}
		limitSQL = " LIMIT ? OFFSET ?"
		args = append(args, page.limit, page.offset)
	}
	rows, err := s.db.ReadMain().QueryContext(ctx, `
		SELECT id, media_type, COALESCE(tmdb_id, 0), title, year, COALESCE(poster_url, ''), COALESCE(overview, '')
		FROM titles
		WHERE `+where+`
		ORDER BY `+order+limitSQL, args...)
	if err != nil {
		return titles, 0, cfg.DeliveryMode, true
	}
	for rows.Next() {
		var it playerOnDemandTitle
		var tmdbID int64
		if rows.Scan(&it.TitleID, &it.MediaType, &tmdbID, &it.Title, &it.Year, &it.PosterURL, &it.Overview) != nil {
			continue
		}
		if user != nil && user.Role == "kid" {
			ok := (allowedTitleIDs != nil && allowedTitleIDs[it.TitleID]) ||
				(tmdbID > 0 && allowedKidKeys != nil && allowedKidKeys[fmt.Sprintf("%s:%d", it.MediaType, tmdbID)])
			if !ok {
				continue
			}
		}
		if goSearch && !strings.Contains(strings.ToLower(it.Title), page.query) && !epNameHit[it.TitleID] {
			continue
		}
		if !sqlPaged {
			total++
			if total <= page.offset || len(titles) >= page.limit {
				continue
			}
		}
		it.SourceCount = titleSrcTotals[it.TitleID]
		it.ActiveStream = activeTitles[it.TitleID]
		titleIdx[it.TitleID] = len(titles)
		titles = append(titles, it)
	}
	_ = rows.Close()

	// Attach episodes for all returned TV series.
	epArgs := []any{}
	marks := []string{}
	for _, it := range titles {
		if it.MediaType == "tv" {
			marks = append(marks, "?")
			epArgs = append(epArgs, it.TitleID)
		}
	}
	if len(marks) == 0 {
		return titles, total, cfg.DeliveryMode, true
	}
	epWhere := "WHERE title_id IN (" + strings.Join(marks, ",") + ")"
	if len(titleIdx) > 0 {
		epRows, err := s.db.ReadMain().QueryContext(ctx, `
			SELECT id, title_id, season_number, episode_number, COALESCE(name, ''), COALESCE(file_path, '')
			FROM episodes `+epWhere+`
			ORDER BY title_id ASC, season_number ASC, episode_number ASC`, epArgs...)
		if err == nil {
			for epRows.Next() {
				var ep playerOnDemandEpisode
				var tid int64
				var fp string
				if epRows.Scan(&ep.EpisodeID, &tid, &ep.Season, &ep.Episode, &ep.Name, &fp) != nil {
					continue
				}
				idx, ok := titleIdx[tid]
				if !ok || titles[idx].MediaType != "tv" {
					continue
				}
				ep.HasLocalFile = strings.TrimSpace(fp) != ""
				ep.SourceCount = srcCounts[srcKey{mt: "tv", tid: tid, eid: ep.EpisodeID}]
				ep.ActiveStream = activeEpisodes[ep.EpisodeID]
				titles[idx].Episodes = append(titles[idx].Episodes, ep)
			}
			_ = epRows.Close()
		}
	}

	return titles, total, cfg.DeliveryMode, true
}

func cleanIndexerQueryTitle(title string) string {
	var b strings.Builder
	prevSpace := false
	for _, r := range strings.TrimSpace(title) {
		switch r {
		case ':', '/', '\\', '|', '?', '*', '"', '<', '>':
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
		case ' ', '\t', '\n', '\r':
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
		default:
			b.WriteRune(r)
			prevSpace = false
		}
	}
	return strings.TrimSpace(b.String())
}

// sanitizeStreamSourcesForUser hides link secrets from everyone. Accounts other than the owner
// also do not see which indexer, release or file a source is.
func sanitizeStreamSourcesForUser(sources []ondemand.StreamSource, isOwner bool) []ondemand.StreamSource {
	out := make([]ondemand.StreamSource, len(sources))
	for i, src := range sources {
		if !isOwner {
			src.SourceURI = ""
			src.Protocol = ""
			src.ReleaseTitle = ""
			src.InfoHash = ""
			src.FileName = ""
			src.FileSize = 0
			src.IndexerName = ""
			src.HealthSummary = ""
		} else {
			src.SourceURI = downloads.RedactString(src.SourceURI)
		}
		out[i] = src
	}
	return out
}

const streamUnavailableText = "This title isn't available for instant streaming right now. Try again in a moment or ask the server owner."

// streamErrorText is what a viewer may read when a source does not open. The raw error can name an
// indexer or Usenet host, so only the owner gets it; for everyone else it goes to the log.
func streamErrorText(err error, isOwner bool) string {
	if isOwner {
		return err.Error()
	}
	for _, plain := range []error{
		ondemand.ErrOnDemandDisabled, ondemand.ErrUserNotAllowed,
		ondemand.ErrVPNKillSwitchBlocked, ondemand.ErrTooManyOnDemandStreams,
	} {
		if errors.Is(err, plain) {
			return plain.Error()
		}
	}
	slog.Warn("on-demand source did not open", "err", downloads.RedactError(err))
	return streamUnavailableText
}

// healthReportForUser keeps only whether the source works for accounts other than the owner.
func healthReportForUser(rep ondemand.HealthReport, isOwner bool) ondemand.HealthReport {
	if isOwner {
		return rep
	}
	out := ondemand.HealthReport{Status: rep.Status, Streamable: rep.Streamable, Summary: "Ready to stream"}
	if !rep.Streamable {
		slog.Warn("on-demand source check failed", "summary", rep.Summary)
		out.Summary = streamUnavailableText
	}
	return out
}

func (s *Server) handleDiscoverOnDemandSources(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil || s.indexers == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand indexer discovery unavailable")
		return
	}
	if !s.checkOnDemandCoolOff(w, r, 10) {
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if user == nil || user.ID <= 0 {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	cfg := s.ondemand.Config(r.Context())
	if !cfg.Enabled() {
		writeError(w, http.StatusConflict, "On-demand streaming is disabled in Download & Keep Only mode.")
		return
	}
	isOwner := hasOwnerPrivilege(user)
	if !isOwner && !user.CanStreamOnDemand {
		writeError(w, http.StatusForbidden, "On-demand streaming is not enabled for your account.")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var req struct {
		MediaType string `json:"media_type"`
		TitleID   int64  `json:"title_id"`
		EpisodeID int64  `json:"episode_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	mt := strings.ToLower(strings.TrimSpace(req.MediaType))
	if mt != "movie" && mt != "tv" || req.TitleID <= 0 {
		writeError(w, http.StatusBadRequest, "media_type ('movie' or 'tv') and title_id are required")
		return
	}
	if !s.kidCanAccessLibraryTitle(r.Context(), user, mt, req.TitleID) {
		writeError(w, http.StatusForbidden, "this title is not on your allowlist")
		return
	}

	caps := player.ClientCapsFromUserAgent(r.UserAgent())
	out, err := s.discoverOnDemandSourcesForTarget(r.Context(), mt, req.TitleID, req.EpisodeID, caps)
	if err != nil {
		if strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "added to your library") {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !isOwner && out.Message != "" {
		// A failed search can name an indexer.
		out.Message = "No streamable source was found for this title."
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sources":          sanitizeStreamSourcesForUser(out.Sources, isOwner),
		"discovered_count": out.DiscoveredCount,
		"total_candidates": out.TotalCandidates,
		"query":            out.Query,
		"message":          out.Message,
	})
}

func (s *Server) handleListOnDemandSources(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if user == nil || user.ID <= 0 {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	cfg := s.ondemand.Config(r.Context())
	if !cfg.Enabled() {
		writeError(w, http.StatusConflict, "On-demand streaming is disabled in Download & Keep Only mode.")
		return
	}
	isOwner := hasOwnerPrivilege(user)
	if !isOwner && !user.CanStreamOnDemand {
		writeError(w, http.StatusForbidden, "On-demand streaming is not enabled for your account.")
		return
	}
	mt := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("media_type")))
	if mt != "movie" && mt != "tv" {
		writeError(w, http.StatusBadRequest, "media_type must be movie or tv")
		return
	}
	titleID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("title_id")), 10, 64)
	epID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("episode_id")), 10, 64)
	if titleID <= 0 {
		writeError(w, http.StatusBadRequest, "title_id is required")
		return
	}
	if !s.kidCanAccessLibraryTitle(r.Context(), user, mt, titleID) {
		writeError(w, http.StatusForbidden, "this title is not on your allowlist")
		return
	}
	sources, err := s.ondemand.Store().ListForLibrary(r.Context(), mt, titleID, epID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list stream sources")
		return
	}
	sources = sanitizeStreamSourcesForUser(sources, hasOwnerPrivilege(user))
	writeJSON(w, http.StatusOK, map[string]any{"sources": sources})
}

func (s *Server) handleSaveOnDemandSource(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	var req struct {
		MediaType    string `json:"media_type"`
		TitleID      int64  `json:"title_id"`
		EpisodeID    int64  `json:"episode_id"`
		Protocol     string `json:"protocol"`
		ReleaseTitle string `json:"release_title"`
		SourceURI    string `json:"source_uri"`
		InfoHash     string `json:"info_hash"`
		FileIndex    int    `json:"file_index"`
		FileName     string `json:"file_name"`
		FileSize     int64  `json:"file_size"`
		IndexerName  string `json:"indexer_name"`
		QualityLabel string `json:"quality_label"`
		ProbeNow     bool   `json:"probe_now"`
	}
	req.FileIndex = -1
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	saved, err := s.ondemand.Store().UpsertSource(r.Context(), ondemand.StreamSource{
		MediaType:           req.MediaType,
		TitleID:             req.TitleID,
		EpisodeID:           req.EpisodeID,
		Protocol:            req.Protocol,
		ReleaseTitle:        strings.TrimSpace(req.ReleaseTitle),
		SourceURI:           strings.TrimSpace(req.SourceURI),
		InfoHash:            strings.TrimSpace(req.InfoHash),
		FileIndex:           req.FileIndex,
		FileName:            strings.TrimSpace(req.FileName),
		FileSize:            req.FileSize,
		IndexerName:         strings.TrimSpace(req.IndexerName),
		QualityLabel:        strings.TrimSpace(req.QualityLabel),
		StreamableContainer: true,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var report *ondemand.HealthReport
	if req.ProbeNow {
		rep, _ := s.ondemand.ProbeSource(r.Context(), saved)
		report = &rep
		if updated, gerr := s.ondemand.Store().GetSource(r.Context(), saved.ID); gerr == nil {
			saved = updated
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"source": saved, "health": report})
}

func (s *Server) acquireOnDemandProbeSlot(user *auth.User, isOwner bool) (func(), bool) {
	if s.onDemandProbeSem == nil {
		return func() {}, true
	}
	var uid int64
	if !isOwner && user != nil && user.ID > 0 {
		uid = user.ID
		s.onDemandProbeMu.Lock()
		if s.onDemandProbeUsers[uid] {
			s.onDemandProbeMu.Unlock()
			return nil, false
		}
		s.onDemandProbeUsers[uid] = true
		s.onDemandProbeMu.Unlock()
	}
	select {
	case s.onDemandProbeSem <- struct{}{}:
		return func() {
			<-s.onDemandProbeSem
			if uid > 0 {
				s.onDemandProbeMu.Lock()
				delete(s.onDemandProbeUsers, uid)
				s.onDemandProbeMu.Unlock()
			}
		}, true
	default:
		if uid > 0 {
			s.onDemandProbeMu.Lock()
			delete(s.onDemandProbeUsers, uid)
			s.onDemandProbeMu.Unlock()
		}
		return nil, false
	}
}

func (s *Server) handleProbeOnDemandSource(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	if !s.checkOnDemandCoolOff(w, r, 20) {
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	isOwner := hasOwnerPrivilege(user)
	cfg := s.ondemand.Config(r.Context())
	if !cfg.Enabled() {
		writeError(w, http.StatusConflict, ondemand.ErrOnDemandDisabled.Error())
		return
	}
	if !isOwner && (user == nil || !user.CanStreamOnDemand) {
		writeError(w, http.StatusForbidden, ondemand.ErrUserNotAllowed.Error())
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid source id")
		return
	}
	src, err := s.ondemand.Store().GetSource(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "stream source not found")
		return
	}
	if !s.kidCanAccessLibraryTitle(r.Context(), user, src.MediaType, src.TitleID) {
		writeError(w, http.StatusForbidden, "this title is not on your allowlist")
		return
	}
	releaseProbe, ok := s.acquireOnDemandProbeSlot(user, isOwner)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "another stream health check is already running; try again shortly")
		return
	}
	defer releaseProbe()
	rep, err := s.ondemand.ProbeSource(r.Context(), src)
	if err != nil {
		writeError(w, http.StatusBadGateway, streamErrorText(err, isOwner))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"health": healthReportForUser(rep, isOwner)})
}

func (s *Server) handleDeleteOnDemandSource(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid source id")
		return
	}
	if err := s.ondemand.Store().DeleteSource(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "stream source not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

type onDemandPlayRequest struct {
	SourceID         int64              `json:"source_id"`
	MediaType        string             `json:"media_type"`
	TitleID          int64              `json:"title_id"`
	EpisodeID        int64              `json:"episode_id"`
	Quality          string             `json:"quality"`
	StartS           float64            `json:"start_s"`
	ForceTranscode   bool               `json:"force_transcode"`
	AcknowledgeNoVPN bool               `json:"acknowledge_no_vpn"`
	DontShowAgain    bool               `json:"dont_show_again"`
	Client           *player.ClientCaps `json:"client"`
}

func (s *Server) startHLSForOnDemand(ctx context.Context, r *http.Request, user *auth.User, sess *ondemand.ActiveSession, quality string, startS float64, forceTranscode bool, client *player.ClientCaps) (player.LiveSessionInfo, player.PlaybackDecision, bool, error) {
	policy := media.LoadLiveTranscodePolicy(ctx, s.db)
	caps := player.ClientCapsFromUserAgent(r.UserAgent())
	if client != nil {
		caps = *client
	}
	if strings.TrimSpace(quality) != "" {
		caps.QualityPreset = quality
	}
	caps.ForceTranscode = forceTranscode

	if len(sess.Inspect.Video) > 0 && policy.Enabled && hasFFmpegBinary() {
		d := player.DecidePlayback(sess.Inspect, caps, policy)
		// Only launch a background HLS FFmpeg process for clients that actually play native HLS (e.g. Safari/iOS).
		// Chrome/Firefox/Edge play progressive fMP4 on demand so we avoid running two competing FFmpeg readers.
		if caps.SupportsHLS && d.Mode != player.ModeUnavailable {
			if d.Mode == player.ModeDirectPlay {
				d.Mode = player.ModeDirectStream
				d.CopyVideo = true
				d.Delivery = player.DeliveryHLS
				d.Reason = "remuxing on-demand stream to HLS"
			}
			maxStreams := 0
			if !hasOwnerPrivilege(user) {
				maxStreams = auth.ClampMaxStreams(user.MaxStreams)
			}
			hlsInfo, err := s.liveTranscode.StartHLS(ctx, player.LiveStartRequest{
				UserID:     user.ID,
				Username:   user.Username,
				MaxStreams: maxStreams,
				InputURL:   sess.LoopbackURL,
				InputName:  sess.FileName,
				RelPath:    sess.FileName,
				Source:     sess.Inspect,
				Decision:   d,
				Policy:     policy,
				StartS:     startS,
				OnTouch:    sess.Touch,
			})
			if err != nil {
				return player.LiveSessionInfo{}, d, false, err
			}
			return hlsInfo, d, true, nil
		}
		if d.Mode != player.ModeUnavailable {
			if d.Mode == player.ModeDirectPlay {
				d.Mode = player.ModeDirectStream
				d.CopyVideo = true
				d.Delivery = player.DeliveryFMP4
				d.Reason = "remuxing on-demand stream to fragmented MP4"
			}
			return player.LiveSessionInfo{}, d, false, nil
		}
	}
	// Direct progressive stream fallback (e.g., native MP4 or ffprobe unavailable).
	d := player.PlaybackDecision{
		Mode:     player.ModeDirectPlay,
		Delivery: player.DeliveryFile,
		Reason:   "direct on-demand range stream",
	}
	return player.LiveSessionInfo{}, d, false, nil
}

func (s *Server) handleOnDemandPlay(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	if !s.checkOnDemandCoolOff(w, r, 15) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	var req onDemandPlayRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if u, _ := auth.UserFromContext(r.Context()); u != nil {
		if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), u); blocked {
			writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
			return
		}
	}
	if math.IsNaN(req.StartS) || math.IsInf(req.StartS, 0) || req.StartS < 0 {
		req.StartS = 0
	}

	user, _ := auth.UserFromContext(r.Context())
	isOwner := hasOwnerPrivilege(user)
	cfg := s.ondemand.Config(r.Context())
	if !cfg.Enabled() {
		writeError(w, http.StatusConflict, ondemand.ErrOnDemandDisabled.Error())
		return
	}
	if !isOwner && !user.CanStreamOnDemand {
		writeError(w, http.StatusForbidden, ondemand.ErrUserNotAllowed.Error())
		return
	}

	var src ondemand.StreamSource
	var err error
	if req.SourceID > 0 {
		src, err = s.ondemand.Store().GetSource(r.Context(), req.SourceID)
		if err != nil {
			writeError(w, http.StatusNotFound, "stream source not found in library")
			return
		}
	} else {
		mt := strings.ToLower(strings.TrimSpace(req.MediaType))
		if (mt != "movie" && mt != "tv") || req.TitleID <= 0 {
			writeError(w, http.StatusBadRequest, "title must be in your library (media_type and title_id required)")
			return
		}
		sources, lerr := s.ondemand.Store().ListForLibrary(r.Context(), mt, req.TitleID, req.EpisodeID)
		if lerr != nil || len(sources) == 0 {
			writeError(w, http.StatusNotFound, "no on-demand stream source attached to this library title yet")
			return
		}
		// Pick first streamable non-dead candidate respecting preferred protocol.
		picked := false
		for _, cand := range sources {
			if cand.HealthStatus == "dead" || !cand.StreamableContainer {
				continue
			}
			if cfg.PreferProtocol != ondemand.PreferProtocolAuto && cand.Protocol != cfg.PreferProtocol {
				continue
			}
			src = cand
			picked = true
			break
		}
		if !picked {
			for _, cand := range sources {
				if cand.HealthStatus != "dead" && cand.StreamableContainer {
					src = cand
					picked = true
					break
				}
			}
		}
		if !picked {
			writeError(w, http.StatusConflict, "no healthy streamable source is available for this title")
			return
		}
	}

	// Enforce Kid allowlist on the Library title.
	if !s.kidCanAccessLibraryTitle(r.Context(), user, src.MediaType, src.TitleID) {
		writeError(w, http.StatusForbidden, "this title is not on your allowlist")
		return
	}

	vpn := s.ondemand.VPNStatus(r.Context())
	hudVPN := vpn
	if !isOwner {
		hudVPN.PublicIP = ""
	}
	if !isOwner && src.Protocol == "torrent" && !vpn.Connected {
		writeError(w, http.StatusConflict, "This stream is currently unavailable without VPN protection.")
		return
	}
	if src.Protocol == "torrent" && !vpn.Connected {
		if vpn.KillSwitchEnabled {
			writeJSON(w, http.StatusConflict, map[string]any{
				"detail":               ondemand.ErrVPNKillSwitchBlocked.Error(),
				"vpn_kill_switch_halt": true,
				"vpn":                  hudVPN,
			})
			return
		}
		if !req.AcknowledgeNoVPN && !user.OnDemandVPNWarnDismissed {
			writeJSON(w, http.StatusOK, map[string]any{
				"vpn_warning_required": true,
				"protocol":             "torrent",
				"source_id":            src.ID,
				"vpn":                  hudVPN,
				"message":              "No active VPN detected. Streaming via BitTorrent exposes your IP address to peers in the swarm.",
			})
			return
		}
		if req.AcknowledgeNoVPN && req.DontShowAgain && user.ID > 0 {
			_ = s.auth.SetOnDemandVPNWarnDismissed(r.Context(), user.ID, true)
		}
	}

	maxPerUser := 0
	if !isOwner && user != nil {
		maxPerUser = auth.ClampMaxStreams(user.MaxStreams)
	}
	sess, _, err := s.ondemand.OpenSessionWithReuse(r.Context(), ondemand.StartParams{
		UserID:     user.ID,
		Username:   user.Username,
		IsOwner:    isOwner,
		CanStream:  user.CanStreamOnDemand,
		MaxPerUser: maxPerUser,
		Source:     src,
		AllowNoVPN: isOwner && (req.AcknowledgeNoVPN || user.OnDemandVPNWarnDismissed),
	})
	if err != nil {
		if errors.Is(err, ondemand.ErrTooManyOnDemandStreams) {
			writeError(w, http.StatusTooManyRequests, err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, streamErrorText(err, isOwner))
		return
	}

	hlsInfo, dec, hasHLS, err := s.startHLSForOnDemand(r.Context(), r, user, sess, req.Quality, req.StartS, req.ForceTranscode, req.Client)
	if err != nil {
		s.ondemand.ReleaseFailedOpen(sess.ID, user.ID, isOwner)
		writeLiveError(w, err)
		return
	}
	if r.Context().Err() != nil {
		s.ondemand.ReleaseFailedOpen(sess.ID, user.ID, isOwner)
		if hasHLS && hlsInfo.ID != "" && s.liveTranscode != nil {
			_ = s.liveTranscode.StopSession(hlsInfo.ID, user.ID)
		}
		return
	}

	resp := buildOnDemandPlayPayload(user, sess, src, hlsInfo, dec, hasHLS, hudVPN, isOwner, false)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) ondemandAllowed(ctx context.Context, user *auth.User) (int, string) {
	if s.ondemand == nil {
		return http.StatusServiceUnavailable, "on-demand manager unavailable"
	}
	if !s.ondemand.Config(ctx).Enabled() {
		return http.StatusConflict, ondemand.ErrOnDemandDisabled.Error()
	}
	if user == nil || (!hasOwnerPrivilege(user) && !user.CanStreamOnDemand) {
		return http.StatusForbidden, ondemand.ErrUserNotAllowed.Error()
	}
	if blocked, pStatus, _, pDetail := s.CheckPlaybackPolicy(ctx, user); blocked {
		return pStatus, pDetail
	}
	return 0, ""
}

func (s *Server) handleOnDemandKeepalive(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	isOwner := hasOwnerPrivilege(user)
	if code, msg := s.ondemandAllowed(r.Context(), user); code != 0 {
		if user != nil {
			_ = s.ondemand.StopSession(r.PathValue("id"), user.ID, isOwner)
		}
		writeError(w, code, msg)
		return
	}
	sess, err := s.ondemand.GetSession(r.PathValue("id"), user.ID, isOwner)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	sess.Touch()
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var req struct {
		HLSSessionID string   `json:"hls_session_id"`
		PositionS    *float64 `json:"position_s"`
		DurationS    *float64 `json:"duration_s"`
		Paused       *bool    `json:"paused"`
		ClientName   string   `json:"client_name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	hlsAlive := false
	if req.HLSSessionID != "" && s.liveTranscode != nil {
		hlsAlive = s.liveTranscode.TouchSession(req.HLSSessionID, user.ID)
	}
	paused := req.Paused != nil && *req.Paused
	s.recordOnDemandKeepalive(r.Context(), r, user, sess, req.PositionS, req.DurationS, paused, req.ClientName)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"hls_alive": hlsAlive,
	})
}

func (s *Server) handleOnDemandSeek(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	isOwner := hasOwnerPrivilege(user)
	if code, msg := s.ondemandAllowed(r.Context(), user); code != 0 {
		if user != nil {
			_ = s.ondemand.StopSession(r.PathValue("id"), user.ID, isOwner)
		}
		writeError(w, code, msg)
		return
	}
	sess, err := s.ondemand.GetSession(r.PathValue("id"), user.ID, isOwner)
	if err != nil {
		s.ondemandCoolOff.RecordFault(s.requestClientIP(r))
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var req struct {
		StartS         float64            `json:"start_s"`
		Quality        string             `json:"quality"`
		ForceTranscode bool               `json:"force_transcode"`
		OldHLSID       string             `json:"old_hls_session_id"`
		Client         *player.ClientCaps `json:"client"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if u, _ := auth.UserFromContext(r.Context()); u != nil {
		if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), u); blocked {
			writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
			return
		}
	}
	if math.IsNaN(req.StartS) || math.IsInf(req.StartS, 0) || req.StartS < 0 {
		req.StartS = 0
	}
	if req.OldHLSID != "" && s.liveTranscode != nil {
		_ = s.liveTranscode.StopSession(req.OldHLSID, user.ID)
	}
	hlsInfo, dec, hasHLS, err := s.startHLSForOnDemand(r.Context(), r, user, sess, req.Quality, req.StartS, req.ForceTranscode, req.Client)
	if err != nil {
		writeLiveError(w, err)
		return
	}
	if r.Context().Err() != nil {
		if hasHLS && hlsInfo.ID != "" && s.liveTranscode != nil {
			_ = s.liveTranscode.StopSession(hlsInfo.ID, user.ID)
		}
		return
	}
	vpn := s.ondemand.VPNStatus(r.Context())
	if !isOwner {
		vpn.PublicIP = ""
	}
	resp := buildOnDemandPlayPayload(user, sess, sess.Source, hlsInfo, dec, hasHLS, vpn, isOwner, false)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleOnDemandFailover(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	if !s.checkOnDemandCoolOff(w, r, 12) {
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	isOwner := hasOwnerPrivilege(user)
	if code, msg := s.ondemandAllowed(r.Context(), user); code != 0 {
		if user != nil {
			_ = s.ondemand.StopSession(r.PathValue("id"), user.ID, isOwner)
		}
		writeError(w, code, msg)
		return
	}
	oldSess, err := s.ondemand.GetSession(r.PathValue("id"), user.ID, isOwner)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var req struct {
		StartS           float64            `json:"start_s"`
		Quality          string             `json:"quality"`
		AcknowledgeNoVPN bool               `json:"acknowledge_no_vpn"`
		Client           *player.ClientCaps `json:"client"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if math.IsNaN(req.StartS) || math.IsInf(req.StartS, 0) || req.StartS < 0 {
		req.StartS = 0
	}

	// Mark failing source degraded and search for next healthy alternative for the same Library item.
	if oldSess.Source.ID > 0 {
		_ = s.ondemand.Store().MarkHealth(r.Context(), oldSess.Source.ID, "degraded", "mid-stream failover triggered", true)
	}
	candidates, err := s.ondemand.Store().ListForLibrary(r.Context(), oldSess.Source.MediaType, oldSess.Source.TitleID, oldSess.Source.EpisodeID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not query failover sources")
		return
	}
	vpn := s.ondemand.VPNStatus(r.Context())
	var nextSrc *ondemand.StreamSource
	for i := range candidates {
		c := candidates[i]
		if c.ID == oldSess.Source.ID || c.HealthStatus == "dead" || !c.StreamableContainer {
			continue
		}
		if c.Protocol == "torrent" && !vpn.Connected && (!isOwner || vpn.KillSwitchEnabled) {
			continue
		}
		nextSrc = &c
		break
	}
	if nextSrc == nil {
		writeError(w, http.StatusConflict, "no alternative healthy stream source available for failover")
		return
	}

	_ = s.ondemand.StopSession(oldSess.ID, user.ID, isOwner)
	maxPerUser := 0
	if !isOwner && user != nil {
		maxPerUser = auth.ClampMaxStreams(user.MaxStreams)
	}
	newSess, _, err := s.ondemand.OpenSessionWithReuse(r.Context(), ondemand.StartParams{
		UserID:     user.ID,
		Username:   user.Username,
		IsOwner:    isOwner,
		CanStream:  user.CanStreamOnDemand,
		MaxPerUser: maxPerUser,
		Source:     *nextSrc,
		AllowNoVPN: isOwner && (req.AcknowledgeNoVPN || user.OnDemandVPNWarnDismissed),
	})
	if err != nil {
		if errors.Is(err, ondemand.ErrTooManyOnDemandStreams) {
			writeError(w, http.StatusTooManyRequests, err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, streamErrorText(err, isOwner))
		return
	}
	hlsInfo, dec, hasHLS, err := s.startHLSForOnDemand(r.Context(), r, user, newSess, req.Quality, req.StartS, false, req.Client)
	if err != nil {
		s.ondemand.ReleaseFailedOpen(newSess.ID, user.ID, isOwner)
		writeLiveError(w, err)
		return
	}
	if r.Context().Err() != nil {
		s.ondemand.ReleaseFailedOpen(newSess.ID, user.ID, isOwner)
		if hasHLS && hlsInfo.ID != "" && s.liveTranscode != nil {
			_ = s.liveTranscode.StopSession(hlsInfo.ID, user.ID)
		}
		return
	}
	if !isOwner {
		vpn.PublicIP = ""
	}
	resp := buildOnDemandPlayPayload(user, newSess, *nextSrc, hlsInfo, dec, hasHLS, vpn, isOwner, len(candidates) > 2)
	resp["failover"] = true
	writeJSON(w, http.StatusOK, resp)
}

func keptStream(src ondemand.StreamSource) downloads.KeptStream {
	return downloads.KeptStream{
		TitleID: src.TitleID, EpisodeID: src.EpisodeID, Movie: src.MediaType == "movie",
		ReleaseTitle: src.ReleaseTitle, SizeBytes: src.FileSize,
	}
}

func (s *Server) handleOnDemandKeep(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	id := r.PathValue("id")
	dlID, err := s.ondemand.PromoteToLibrary(r.Context(), id)
	if errors.Is(err, downloads.ErrAlreadyInLibrary) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, downloads.RedactError(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"promoted":    true,
		"download_id": dlID,
	})
}

func (s *Server) ondemandUserStillAuthorized(r *http.Request, role string) bool {
	if role == "" {
		return false
	}
	authed := false
	s.auth.Require(func(_ http.ResponseWriter, rr *http.Request) {
		u, has := auth.UserFromContext(rr.Context())
		if !has || u == nil || u.Role != role || (!hasOwnerPrivilege(u) && !u.CanStreamOnDemand) {
			return
		}
		if blocked, _, _, _ := s.CheckPlaybackPolicy(rr.Context(), u); blocked {
			return
		}
		authed = true
	})(discardResponse{h: http.Header{}}, r)
	return authed
}

func (s *Server) ondemandStreamStillAllowed(r *http.Request, sessionID, role string) bool {
	if s.ondemand == nil || !s.ondemand.Config(r.Context()).Enabled() {
		return false
	}
	if !s.ondemandUserStillAuthorized(r, role) {
		return false
	}
	if _, err := s.ondemand.GetSessionAny(sessionID); err != nil {
		return false
	}
	return true
}

func (s *Server) handleOnDemandDirectStream(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	isOwner := hasOwnerPrivilege(user)
	if code, msg := s.ondemandAllowed(r.Context(), user); code != 0 {
		if user != nil {
			_ = s.ondemand.StopSession(r.PathValue("id"), user.ID, isOwner)
		}
		writeError(w, code, msg)
		return
	}
	sess, err := s.ondemand.GetSession(r.PathValue("id"), user.ID, isOwner)
	if err != nil {
		s.ondemandCoolOff.RecordFault(s.requestClientIP(r))
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	releaseSlot, ok := s.acquirePlayerStreamSlot(user)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "maximum concurrent playback streams reached")
		return
	}
	defer releaseSlot()

	reader, err := sess.OpenReader(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, streamErrorText(err, isOwner))
		return
	}
	defer func() { _ = reader.Close() }()
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	aw := &reauthResponseWriter{
		ResponseWriter: w,
		check:          func() bool { return s.ondemandStreamStillAllowed(r, sess.ID, user.Role) },
	}
	http.ServeContent(aw, r, sess.FileName, sess.CreatedAt, reader)
}

func (s *Server) handleOnDemandFMP4Stream(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	isOwner := hasOwnerPrivilege(user)
	if code, msg := s.ondemandAllowed(r.Context(), user); code != 0 {
		if user != nil {
			_ = s.ondemand.StopSession(r.PathValue("id"), user.ID, isOwner)
		}
		writeError(w, code, msg)
		return
	}
	sess, err := s.ondemand.GetSession(r.PathValue("id"), user.ID, isOwner)
	if err != nil {
		s.ondemandCoolOff.RecordFault(s.requestClientIP(r))
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	q := r.URL.Query()
	var startS float64
	if v, perr := strconv.ParseFloat(strings.TrimSpace(q.Get("start")), 64); perr == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
		startS = v
	}
	policy := media.LoadLiveTranscodePolicy(r.Context(), s.db)
	caps := player.ClientCapsFromUserAgent(r.UserAgent())
	caps.SupportsHLS = false
	if qual := strings.TrimSpace(q.Get("quality")); qual != "" {
		caps.QualityPreset = qual
	}
	if lang := strings.TrimSpace(q.Get("lang")); lang != "" {
		caps.PreferredAudioLang = lang
	}
	d := player.DecidePlayback(sess.Inspect, caps, policy)
	if d.Mode == player.ModeDirectPlay {
		d.Mode = player.ModeDirectStream
		d.CopyVideo = true
		d.Delivery = player.DeliveryFMP4
	}
	if d.Mode == player.ModeUnavailable {
		writeError(w, http.StatusConflict, d.Reason)
		return
	}
	releaseSlot, ok := s.acquirePlayerStreamSlot(user)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "maximum concurrent playback streams reached for your account")
		return
	}
	defer releaseSlot()
	maxStreams := 0
	if !hasOwnerPrivilege(user) {
		maxStreams = auth.ClampMaxStreams(user.MaxStreams)
	}
	sess.Touch()
	slog.Info("ondemand fMP4 request",
		"session", sess.ID, "user", user.Username, "file", sess.FileName,
		"start_s", startS, "mode", d.Mode, "video_stream", d.VideoStream, "audio_stream", d.AudioStream, "lang", caps.PreferredAudioLang)
	lw := &touchingLazyStreamWriter{
		lazyStreamWriter: lazyStreamWriter{w: w, rc: http.NewResponseController(w)},
		touch:            sess.Touch,
		check:            func() bool { return s.ondemandStreamStillAllowed(r, sess.ID, user.Role) },
	}
	err = s.liveTranscode.StreamFMP4(r.Context(), lw, player.LiveStartRequest{
		UserID: user.ID, Username: user.Username, MaxStreams: maxStreams, InputURL: sess.LoopbackURL, InputName: sess.FileName, RelPath: sess.FileName,
		Source: sess.Inspect, Decision: d, Policy: policy, StartS: startS,
	})
	if err != nil && r.Context().Err() == nil {
		if !lw.wrote {
			writeLiveError(w, err)
		} else {
			// Abort the chunked HTTP response so the browser receives a network error rather than a false clean EOF.
			panic(http.ErrAbortHandler)
		}
	}
}

var errStreamRevoked = errors.New("stream authorization revoked")

type reauthResponseWriter struct {
	http.ResponseWriter
	check     func() bool
	lastCheck int64
}

func (rw *reauthResponseWriter) Unwrap() http.ResponseWriter { return rw.ResponseWriter }

func (rw *reauthResponseWriter) Write(p []byte) (int, error) {
	if rw.check != nil {
		now := time.Now().Unix()
		if now-rw.lastCheck >= 15 {
			rw.lastCheck = now
			if !rw.check() {
				return 0, errStreamRevoked
			}
		}
	}
	return rw.ResponseWriter.Write(p)
}

type touchingLazyStreamWriter struct {
	lazyStreamWriter
	touch     func()
	check     func() bool
	lastTouch int64
	lastCheck int64
}

func (t *touchingLazyStreamWriter) Write(p []byte) (int, error) {
	if t.check != nil {
		now := time.Now().Unix()
		if now-t.lastCheck >= 15 {
			t.lastCheck = now
			if !t.check() {
				return 0, errStreamRevoked
			}
		}
	}
	n, err := t.lazyStreamWriter.Write(p)
	if n > 0 && t.touch != nil {
		now := time.Now().Unix()
		if now-t.lastTouch >= 2 {
			t.lastTouch = now
			t.touch()
		}
	}
	return n, err
}

func (s *Server) handleOnDemandStop(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	id := r.PathValue("id")
	var uid int64
	if user != nil {
		uid = user.ID
	}
	isOwner := hasOwnerPrivilege(user)
	sess, err := s.ondemand.GetSession(id, uid, isOwner)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	s.flushOnDemandSessionHistory(r.Context(), id, sess.UserID)
	if err := s.ondemand.StopSession(id, uid, isOwner); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stopped": true})
}

package ondemand

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/torrent"
	"github.com/vibarr/vibarr/internal/vpn"
)

const (
	defaultSessionIdleTimeout = 15 * time.Minute
	sessionReapInterval       = 30 * time.Second
)

var (
	// ErrOnDemandDisabled is returned when delivery_mode is set to download-only.
	ErrOnDemandDisabled = errors.New("on-demand streaming is turned off in Settings (Download & Keep only)")
	// ErrUserNotAllowed is returned when a non-owner account does not have can_stream_ondemand enabled.
	ErrUserNotAllowed = errors.New("on-demand streaming is not enabled for your account; ask the server owner to turn it on in Users")
	// ErrVPNKillSwitchBlocked is returned when a torrent stream is requested with Kill-Switch enabled and VPN down.
	ErrVPNKillSwitchBlocked = errors.New("VPN Kill-Switch is active and the VPN tunnel is disconnected")
	// ErrTooManyOnDemandStreams is returned when concurrent stream caps are reached.
	ErrTooManyOnDemandStreams = errors.New("maximum concurrent on-demand streams reached; close another stream first")
	// ErrStreamNotFound is returned when an on-demand session id does not exist or belongs to another user.
	ErrStreamNotFound = errors.New("on-demand stream session not found")
)

// VPNStatusSnapshot reports live VPN tunnel state for the player HUD and pre-play safety checks.
type VPNStatusSnapshot struct {
	Connected         bool   `json:"connected"`
	KillSwitchEnabled bool   `json:"kill_switch_enabled"`
	Status            string `json:"status"` // connected | disconnected | unconfigured | disabled | unreachable
	PublicIP          string `json:"public_ip,omitempty"`
	Country           string `json:"country,omitempty"`
	Reason            string `json:"reason,omitempty"`
}

// ManagerDeps wires external Vibarr services into the on-demand orchestrator cleanly without cycles.
type ManagerDeps struct {
	DB               *db.Manager
	ResolveCacheRoot func() string
	CheckVPN         func(ctx context.Context) VPNStatusSnapshot
	FetchRemoteBlob  func(ctx context.Context, protocol, rawURL string) (data []byte, magnetURI string, err error)
	UsenetFetcher    func(ctx context.Context) (ArticleFetcher, error)
	PromoteTorrent   func(ctx context.Context, src StreamSource, mi *torrent.MetaInfo, readPiece func(idx int) ([]byte, bool)) (int64, error)
	PromoteUsenet    func(ctx context.Context, src StreamSource, nzbData []byte) (int64, error)
	AllowLocal       bool // tests only
	Logger           *slog.Logger
}

// SessionInfo is the JSON-safe live summary of an active on-demand stream session.
type SessionInfo struct {
	ID           string            `json:"id"`
	UserID       int64             `json:"user_id"`
	Username     string            `json:"username"`
	SourceID     int64             `json:"source_id"`
	MediaType    string            `json:"media_type"`
	TitleID      int64             `json:"title_id"`
	EpisodeID    int64             `json:"episode_id,omitempty"`
	Protocol     string            `json:"protocol"` // torrent | usenet
	ReleaseTitle string            `json:"release_title"`
	FileName     string            `json:"file_name"`
	FileSize     int64             `json:"file_size"`
	CacheUsedMB  int64             `json:"cache_used_mb"`
	CacheCapMB   int64             `json:"cache_cap_mb"`
	Peers        int               `json:"peers,omitempty"`
	Seeds        int               `json:"seeds,omitempty"`
	WebSeeds     int               `json:"web_seeds,omitempty"`
	DownloadRate int64             `json:"download_rate,omitempty"`
	BufferedPct  float64           `json:"buffered_pct,omitempty"`
	IsRAR        bool              `json:"is_rar,omitempty"`
	Promoted     bool              `json:"promoted,omitempty"`
	VPN          VPNStatusSnapshot `json:"vpn"`
	CreatedAt    time.Time         `json:"created_at"`
	LastActiveAt time.Time         `json:"last_active_at"`
}

// ActiveSession holds the live resources for one streaming playback session.
type ActiveSession struct {
	ID          string
	UserID      int64
	Username    string
	Source      StreamSource
	FileName    string
	FileSize    int64
	LoopbackID  string
	LoopbackURL string
	Inspect     media.InspectResult
	CreatedAt   time.Time

	cache              *ChunkCache
	btEngine           *torrent.Engine
	btSess             *torrent.StreamSession
	nzbSess            *UsenetSession
	rawNZB             []byte
	lastActive         atomic.Int64
	promoteMu          sync.Mutex
	promotedDownloadID int64 // guarded by promoteMu
	promoted           atomic.Bool
	activeHolders      int // guarded by Manager.mu
	closeOnce          sync.Once
	onClose            func()
}

// Touch updates the session idle timer.
func (s *ActiveSession) Touch() {
	s.lastActive.Store(time.Now().UnixNano())
}

// OpenReader opens a fresh concurrent-safe reader for direct HTTP playback,
// keeping the session idle timer refreshed during active reads.
func (s *ActiveSession) OpenReader(ctx context.Context) (io.ReadSeekCloser, error) {
	s.Touch()
	var base io.ReadSeekCloser
	var err error
	if s.btSess != nil {
		base, err = s.btSess.OpenReader(ctx)
	} else if s.nzbSess != nil {
		base, err = s.nzbSess.OpenReader(ctx)
	} else {
		return nil, ErrStreamNotFound
	}
	if err != nil {
		return nil, err
	}
	return &touchingReadSeekCloser{ReadSeekCloser: base, sess: s}, nil
}

type touchingReadSeekCloser struct {
	io.ReadSeekCloser
	sess      *ActiveSession
	lastTouch int64
}

func (t *touchingReadSeekCloser) Read(p []byte) (int, error) {
	n, err := t.ReadSeekCloser.Read(p)
	if n > 0 {
		now := time.Now().Unix()
		if now-t.lastTouch >= 2 {
			t.lastTouch = now
			t.sess.Touch()
		}
	}
	return n, err
}

// Close stops all background readers, unregisters the loopback endpoint, and removes rolling cache.
func (s *ActiveSession) Close() {
	s.closeOnce.Do(func() {
		if s.onClose != nil {
			s.onClose()
		}
		if s.btSess != nil {
			_ = s.btSess.Close()
		}
		if s.btEngine != nil {
			_ = s.btEngine.Shutdown(context.Background())
		}
		if s.nzbSess != nil {
			_ = s.nzbSess.Close()
		}
		if s.cache != nil {
			_ = s.cache.Close()
		}
	})
}

// Snapshot produces a JSON-safe live status view of s.
func (s *ActiveSession) Snapshot(vpn VPNStatusSnapshot) SessionInfo {
	info := SessionInfo{
		ID:           s.ID,
		UserID:       s.UserID,
		Username:     s.Username,
		SourceID:     s.Source.ID,
		MediaType:    s.Source.MediaType,
		TitleID:      s.Source.TitleID,
		EpisodeID:    s.Source.EpisodeID,
		Protocol:     s.Source.Protocol,
		ReleaseTitle: s.Source.ReleaseTitle,
		FileName:     s.FileName,
		FileSize:     s.FileSize,
		Promoted:     s.promoted.Load(),
		VPN:          vpn,
		CreatedAt:    s.CreatedAt,
		LastActiveAt: time.Unix(0, s.lastActive.Load()).UTC(),
	}
	if s.cache != nil {
		info.CacheUsedMB = s.cache.UsedBytes() >> 20
		info.CacheCapMB = s.cache.CapBytes() >> 20
	}
	if s.btSess != nil {
		st := s.btSess.Stats()
		info.Peers = st.Peers
		info.Seeds = st.Seeds
		info.WebSeeds = st.WebSeeds
		info.DownloadRate = st.DownloadRate
		info.BufferedPct = st.BufferedPct
	}
	if s.nzbSess != nil {
		info.IsRAR = s.nzbSess.IsRAR()
	}
	return info
}

// Manager coordinates active on-demand streaming sessions, rolling caches, Health Radar probes,
// 1-click Keep promotions, and idle cleanup.
type Manager struct {
	deps     ManagerDeps
	store    *Store
	loopback *LoopbackServer

	mu             sync.Mutex
	sessions       map[string]*ActiveSession
	pending        int
	pendingByUser  map[int64]int
	opening        map[openKey]*openFlight
	userRevokedGen map[int64]uint64
	globalStopGen  uint64
	closed         bool
	stopCh         chan struct{}
	wg             sync.WaitGroup
}

// openKey names one viewer opening one source; a second such request waits for the first.
type openKey struct {
	userID   int64
	sourceID int64
}

type openFlight struct {
	done chan struct{}
	err  error
}

// NewManager creates an on-demand Manager with its own loopback-only HTTP Range server.
func NewManager(deps ManagerDeps) (*Manager, error) {
	ls, err := NewLoopbackServer()
	if err != nil {
		return nil, err
	}
	m := &Manager{
		deps:           deps,
		store:          NewStore(deps.DB),
		loopback:       ls,
		sessions:       make(map[string]*ActiveSession),
		pendingByUser:  make(map[int64]int),
		opening:        make(map[openKey]*openFlight),
		userRevokedGen: make(map[int64]uint64),
		stopCh:         make(chan struct{}),
	}
	// Sweep any leftover cache directories from prior restarts synchronously before
	// returning so a newly opened session's directory can never race with startup cleanup.
	m.cleanOrphanedCacheDirs()
	m.wg.Add(1)
	go m.reapLoop()
	cfg := LoadConfig(context.Background(), deps.DB)
	slog.Info("ondemand manager initialized",
		"delivery_mode", cfg.DeliveryMode,
		"stream_quality", cfg.StreamQuality,
		"cache_cap_mb", cfg.CacheCapMB,
		"max_streams", cfg.MaxConcurrentStreams)
	return m, nil
}

// Store returns the Library-bound stream_sources SQLite store.
func (m *Manager) Store() *Store { return m.store }

// Config loads the persisted on-demand Config.
func (m *Manager) Config(ctx context.Context) Config {
	return LoadConfig(ctx, m.deps.DB)
}

// SaveConfig validates and saves Config.
func (m *Manager) SaveConfig(ctx context.Context, cfg Config) (Config, error) {
	return SaveConfig(ctx, m.deps.DB, cfg)
}

// VPNStatus queries the live VPN tunnel snapshot.
func (m *Manager) VPNStatus(ctx context.Context) VPNStatusSnapshot {
	if m.deps.CheckVPN == nil {
		return VPNStatusSnapshot{Status: "unconfigured"}
	}
	return m.deps.CheckVPN(ctx)
}

func (m *Manager) cacheBaseDir() string {
	root := ""
	if m.deps.ResolveCacheRoot != nil {
		root = strings.TrimSpace(m.deps.ResolveCacheRoot())
	}
	if root == "" {
		root = os.TempDir()
	}
	return filepath.Join(root, "ondemand")
}

func isHexSessionDir(name string) bool {
	if len(name) != 32 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// cleanOrphanedCacheDirs removes leftover 32-hex rolling chunk cache directories from prior
// server restarts or crashes so staging storage never accumulates orphaned stream caches.
func (m *Manager) cleanOrphanedCacheDirs() {
	base := m.cacheBaseDir()
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	removed := 0
	for _, e := range entries {
		if !e.IsDir() || !isHexSessionDir(e.Name()) {
			continue
		}
		m.mu.Lock()
		_, active := m.sessions[e.Name()]
		m.mu.Unlock()
		if active {
			continue
		}
		if err := os.RemoveAll(filepath.Join(base, e.Name())); err == nil {
			removed++
		}
	}
	if removed > 0 {
		slog.Info("cleaned orphaned on-demand stream cache dirs on startup", "count", removed, "dir", base)
	}
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// StartParams describes a viewer's request to open an on-demand stream.
type StartParams struct {
	UserID          int64
	Username        string
	IsOwner         bool
	CanStream       bool
	MaxPerUser      int // per-account concurrent stream cap for non-owners (0 = global cap only)
	Source          StreamSource
	TorrentBytes    []byte // optional pre-fetched .torrent payload
	NZBBytes        []byte // optional pre-fetched .nzb payload
	SkipHealthProbe bool   // true when the caller already verified health in the same request
	AllowNoVPN      bool   // true when Kill-Switch is OFF and viewer acknowledged/dismissed warning
}

// OpenSession opens a live on-demand stream for params.Source and probes it with ffprobe.
func (m *Manager) OpenSession(ctx context.Context, params StartParams) (*ActiveSession, error) {
	sess, _, err := m.OpenSessionWithReuse(ctx, params)
	return sess, err
}

// OpenSessionWithReuse opens a live on-demand stream for params.Source and probes it with ffprobe,
// also reporting whether an existing active session for the same user and source was reused.
func (m *Manager) OpenSessionWithReuse(ctx context.Context, params StartParams) (opened *ActiveSession, reused bool, openErr error) {
	cfg := m.Config(ctx)
	if !cfg.Enabled() {
		return nil, false, ErrOnDemandDisabled
	}
	if !params.IsOwner && !params.CanStream {
		return nil, false, ErrUserNotAllowed
	}

	vpn := m.VPNStatus(ctx)
	requireVPN := false
	if params.Source.Protocol == "torrent" {
		if vpn.KillSwitchEnabled && !vpn.Connected {
			return nil, false, ErrVPNKillSwitchBlocked
		}
		if !vpn.Connected && !params.AllowNoVPN {
			return nil, false, errors.New("torrent VPN warning acknowledgement required")
		}
		// Keep VPN enforcement active whenever Kill-Switch is enabled, the viewer is not an owner,
		// or the stream began under VPN protection so a mid-stream drop never leaks in the clear.
		requireVPN = vpn.KillSwitchEnabled || !params.IsOwner || vpn.Connected
	}

	// Reuse existing live session for same user + same source if already active!
	key := openKey{userID: params.UserID, sourceID: params.Source.ID}
	userActive := 0
	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, false, ErrCacheClosed
		}
		userActive = 0
		var broken *ActiveSession
		for id, existing := range m.sessions {
			if existing.UserID == params.UserID {
				if existing.Source.ID > 0 && existing.Source.ID == params.Source.ID {
					if existing.nzbSess != nil && existing.nzbSess.MissingArticlesExceeded() {
						delete(m.sessions, id)
						broken = existing
						break
					}
					existing.activeHolders++
					existing.Touch()
					m.mu.Unlock()
					return existing, true, nil
				}
				userActive++
			}
		}
		if broken != nil {
			m.mu.Unlock()
			broken.Close()
			continue
		}
		other := m.opening[key]
		if other == nil {
			break
		}
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-other.done:
		}
		// A finished open is picked up by the reuse loop; an open its own caller gave up on is retried.
		if other.err != nil && !errors.Is(other.err, context.Canceled) && !errors.Is(other.err, context.DeadlineExceeded) {
			return nil, false, other.err
		}
	}
	if len(m.sessions)+m.pending >= cfg.MaxConcurrentStreams {
		m.mu.Unlock()
		return nil, false, ErrTooManyOnDemandStreams
	}
	if !params.IsOwner && params.MaxPerUser > 0 && userActive+m.pendingByUser[params.UserID] >= params.MaxPerUser {
		m.mu.Unlock()
		return nil, false, ErrTooManyOnDemandStreams
	}
	m.pending++
	if params.UserID > 0 {
		m.pendingByUser[params.UserID]++
	}
	startUserRevokedGen := m.userRevokedGen[params.UserID]
	startGlobalStopGen := m.globalStopGen
	if params.Source.ID > 0 {
		flight := &openFlight{done: make(chan struct{})}
		m.opening[key] = flight
		defer func() {
			m.mu.Lock()
			delete(m.opening, key)
			m.mu.Unlock()
			flight.err = openErr
			close(flight.done)
		}()
	}
	m.mu.Unlock()

	pendingHeld := true
	releasePendingLocked := func() {
		if !pendingHeld {
			return
		}
		pendingHeld = false
		if m.pending > 0 {
			m.pending--
		}
		if params.UserID > 0 {
			if n := m.pendingByUser[params.UserID] - 1; n > 0 {
				m.pendingByUser[params.UserID] = n
			} else {
				delete(m.pendingByUser, params.UserID)
			}
		}
	}
	releasePending := func() {
		if pendingHeld {
			m.mu.Lock()
			releasePendingLocked()
			m.mu.Unlock()
		}
	}
	defer releasePending()

	sid := newID()
	cacheDir := filepath.Join(m.cacheBaseDir(), sid)

	var sess *ActiveSession
	var err error
	switch params.Source.Protocol {
	case "torrent":
		sess, err = m.openTorrentSession(ctx, sid, cacheDir, cfg, params, requireVPN)
	case "usenet":
		sess, err = m.openUsenetSession(ctx, sid, cacheDir, cfg, params)
	default:
		return nil, false, fmt.Errorf("unsupported stream protocol %q", params.Source.Protocol)
	}
	if err != nil {
		_ = os.RemoveAll(cacheDir)
		return nil, false, err
	}

	// Register on loopback HTTP Range server and inspect codecs/duration via ffprobe.
	lbID, lbURL, err := m.loopback.Register(sess.OpenReader, sess.FileName, sess.FileSize)
	if err != nil {
		sess.Close()
		return nil, false, err
	}
	sess.LoopbackID = lbID
	sess.LoopbackURL = lbURL
	sess.onClose = func() {
		m.loopback.Unregister(lbID)
	}

	ir, perr := media.InspectLoopbackHTTP(ctx, lbURL, sess.FileName, sess.FileSize)
	if perr != nil {
		// Fall back cleanly if ffprobe isn't installed in a minimal test environment.
		if !strings.Contains(perr.Error(), "ffprobe not found") {
			sess.Close()
			return nil, false, fmt.Errorf("stream could not be inspected: %w", perr)
		}
		ir = media.InspectResult{RelPath: sess.FileName, SizeBytes: sess.FileSize}
	}
	sess.Inspect = ir
	sess.CreatedAt = time.Now().UTC()
	sess.Touch()
	if sess.nzbSess != nil {
		sess.nzbSess.SetOnActivity(sess.Touch)
	}

	m.mu.Lock()
	releasePendingLocked()
	if m.closed {
		m.mu.Unlock()
		sess.Close()
		return nil, false, ErrCacheClosed
	}
	if m.globalStopGen != startGlobalStopGen || (params.UserID > 0 && m.userRevokedGen[params.UserID] != startUserRevokedGen) {
		m.mu.Unlock()
		sess.Close()
		return nil, false, ErrUserNotAllowed
	}
	if len(m.sessions) >= cfg.MaxConcurrentStreams {
		m.mu.Unlock()
		sess.Close()
		return nil, false, ErrTooManyOnDemandStreams
	}
	sess.activeHolders = 1
	m.sessions[sid] = sess
	m.mu.Unlock()

	slog.Info("ondemand session ready",
		"session", sid, "user", sess.Username, "protocol", sess.Source.Protocol,
		"file", sess.FileName, "size_mb", sess.FileSize>>20,
		"duration_s", int(ir.DurationSeconds), "video_tracks", len(ir.Video), "audio_tracks", len(ir.Audio))
	return sess, false, nil
}

func (m *Manager) openTorrentSession(ctx context.Context, sid, cacheDir string, cfg Config, params StartParams, requireVPN bool) (*ActiveSession, error) {
	tData := params.TorrentBytes
	magURI := ""
	uri := strings.TrimSpace(params.Source.SourceURI)
	if len(tData) == 0 {
		if strings.HasPrefix(strings.ToLower(uri), "magnet:?") {
			magURI = uri
		} else if uri != "" && m.deps.FetchRemoteBlob != nil {
			b, mag, err := m.deps.FetchRemoteBlob(ctx, "torrent", uri)
			if err != nil {
				return nil, fmt.Errorf("fetch torrent metadata: %w", err)
			}
			if len(b) == 0 && strings.HasPrefix(strings.ToLower(strings.TrimSpace(mag)), "magnet:?") {
				magURI = strings.TrimSpace(mag)
			} else {
				tData = b
			}
		}
	}

	var btSessRef *torrent.StreamSession
	var refMu sync.RWMutex
	cache, err := NewChunkCache(ChunkCacheOptions{
		Dir:      cacheDir,
		CapBytes: cfg.CacheCapBytes(),
		IsProtected: func(k int64) bool {
			refMu.RLock()
			bs := btSessRef
			refMu.RUnlock()
			return bs != nil && bs.IsProtected(k)
		},
		OnEvict: func(k int64) {
			refMu.RLock()
			bs := btSessRef
			refMu.RUnlock()
			if bs != nil {
				bs.OnEvict(k)
			}
		},
	})
	if err != nil {
		return nil, err
	}

	eng := torrent.New(torrent.Options{
		AllowLocal:   m.deps.AllowLocal,
		TickInterval: 250 * time.Millisecond,
		Logger:       m.deps.Logger,
		VPNCheck: func(c context.Context) (bool, string) {
			st := m.VPNStatus(c)
			if !requireVPN && !st.KillSwitchEnabled {
				return true, ""
			}
			return st.Connected, st.Reason
		},
		IncomingAddrCheck: func(local netip.Addr) bool {
			if !requireVPN && !m.VPNStatus(context.Background()).KillSwitchEnabled {
				return true
			}
			return vpn.LocalAddrMatchesDefaultRoute(local)
		},
	})
	tcfg := torrent.DefaultConfig()
	tcfg.Enabled = true
	tcfg.RequireVPN = true
	tcfg.ListenPort = 0
	tcfg.MaxPeersPerTorrent = 40
	if err := eng.ApplyConfig(tcfg); err != nil {
		_ = cache.Close()
		_ = eng.Shutdown(context.Background())
		return nil, err
	}

	btSess, err := eng.OpenStream(ctx, torrent.StreamOptions{
		TorrentData:     tData,
		MagnetURI:       magURI,
		Cache:           cache,
		FileIndex:       params.Source.FileIndex,
		HeadTailBytes:   2 << 20,
		ReadaheadPieces: 12,
		MetadataTimeout: 40 * time.Second,
	})
	if err != nil {
		_ = cache.Close()
		_ = eng.Shutdown(context.Background())
		return nil, err
	}
	refMu.Lock()
	btSessRef = btSess
	refMu.Unlock()

	return &ActiveSession{
		ID:       sid,
		UserID:   params.UserID,
		Username: params.Username,
		Source:   params.Source,
		FileName: btSess.FileName(),
		FileSize: btSess.FileSize(),
		cache:    cache,
		btEngine: eng,
		btSess:   btSess,
	}, nil
}

func closeFetcherIfCloser(f ArticleFetcher) {
	if c, ok := f.(io.Closer); ok {
		_ = c.Close()
	}
}

func (m *Manager) openUsenetSession(ctx context.Context, sid, cacheDir string, cfg Config, params StartParams) (*ActiveSession, error) {
	if m.deps.UsenetFetcher == nil {
		return nil, errors.New("Usenet streaming is not configured")
	}
	fetcher, err := m.deps.UsenetFetcher(ctx)
	if err != nil {
		return nil, err
	}
	handedOff := false
	defer func() {
		if !handedOff {
			closeFetcherIfCloser(fetcher)
		}
	}()

	nzbData := params.NZBBytes
	if len(nzbData) == 0 && strings.TrimSpace(params.Source.SourceURI) != "" && m.deps.FetchRemoteBlob != nil {
		b, _, ferr := m.deps.FetchRemoteBlob(ctx, "usenet", params.Source.SourceURI)
		if ferr != nil {
			return nil, fmt.Errorf("fetch NZB: %w", ferr)
		}
		nzbData = b
	}
	if len(nzbData) == 0 {
		return nil, errors.New("NZB payload is empty")
	}

	// Fast upfront Health Radar check (unless caller already probed this exact payload moments ago).
	if !params.SkipHealthProbe {
		rep := ProbeNZBHealth(ctx, nzbData, fetcher)
		if params.Source.ID > 0 {
			_ = m.store.MarkHealth(ctx, params.Source.ID, rep.Status, rep.Summary, rep.Streamable)
		}
		if !rep.Streamable {
			return nil, errors.New(rep.Summary)
		}
	}

	cache, err := NewChunkCache(ChunkCacheOptions{
		Dir:      cacheDir,
		CapBytes: cfg.CacheCapBytes(),
	})
	if err != nil {
		return nil, err
	}

	nzbSess, err := OpenUsenetSession(ctx, nzbData, fetcher, cache)
	if err != nil {
		_ = cache.Close()
		return nil, err
	}
	if srcID := params.Source.ID; srcID > 0 {
		nzbSess.SetOnMissingArticles(func() {
			mctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = m.store.MarkHealth(mctx, srcID, "dead", "Too many Usenet articles are missing to play this release", false)
		})
	}
	handedOff = true
	return &ActiveSession{
		ID:       sid,
		UserID:   params.UserID,
		Username: params.Username,
		Source:   params.Source,
		FileName: nzbSess.FileName(),
		FileSize: nzbSess.FileSize(),
		cache:    cache,
		nzbSess:  nzbSess,
		rawNZB:   nzbData,
	}, nil
}

// releaseIsGone reports whether a failed fetch proves the release itself is gone or unusable.
// Rate limits, quotas, server errors and lost connections pass, so they prove nothing.
func releaseIsGone(err error) bool {
	msg := err.Error()
	for _, sure := range []string{"(HTTP 404)", "(HTTP 410)", "downloaded file is not a valid"} {
		if strings.Contains(msg, sure) {
			return true
		}
	}
	return false
}

// failedFetchReport describes a failed fetch and saves it only when the release is really gone,
// so a short indexer problem leaves the source available for the next Play.
func (m *Manager) failedFetchReport(ctx context.Context, src StreamSource, prefix string, err error) HealthReport {
	rep := HealthReport{Protocol: src.Protocol, Status: "unknown", Summary: prefix + err.Error()}
	if releaseIsGone(err) {
		rep.Status = "dead"
		_ = m.store.MarkHealth(ctx, src.ID, rep.Status, rep.Summary, false)
	}
	return rep
}

// ProbeSource runs the Pre-Play Health Radar against a saved StreamSource and persists its status.
func (m *Manager) ProbeSource(ctx context.Context, src StreamSource) (HealthReport, error) {
	rep, _, err := m.ProbeSourceWithPayload(ctx, src)
	return rep, err
}

// ProbeSourceWithPayload runs the Pre-Play Health Radar and also returns the fetched NZB/torrent bytes
// so callers opening the session right away can skip re-downloading the release metadata.
func (m *Manager) ProbeSourceWithPayload(ctx context.Context, src StreamSource) (HealthReport, []byte, error) {
	switch src.Protocol {
	case "usenet":
		if m.deps.UsenetFetcher == nil {
			return HealthReport{Protocol: "usenet", Status: "dead", Summary: "No Usenet server configured"}, nil, nil
		}
		fetcher, err := m.deps.UsenetFetcher(ctx)
		if err != nil {
			return HealthReport{Protocol: "usenet", Status: "dead", Summary: err.Error()}, nil, nil
		}
		defer closeFetcherIfCloser(fetcher)
		if m.deps.FetchRemoteBlob == nil {
			return HealthReport{Protocol: "usenet", Status: "unknown", Summary: "NZB fetch unavailable"}, nil, nil
		}
		nzbData, _, err := m.deps.FetchRemoteBlob(ctx, "usenet", src.SourceURI)
		if err != nil {
			return m.failedFetchReport(ctx, src, "Could not download NZB: ", err), nil, nil
		}
		rep := ProbeNZBHealth(ctx, nzbData, fetcher)
		_ = m.store.MarkHealth(ctx, src.ID, rep.Status, rep.Summary, rep.Streamable)
		return rep, nzbData, nil

	case "torrent":
		uri := strings.TrimSpace(src.SourceURI)
		if strings.HasPrefix(strings.ToLower(uri), "magnet:?") {
			mag, err := torrent.ParseMagnet(uri)
			if err != nil {
				rep := HealthReport{Protocol: "torrent", Status: "dead", Summary: "Invalid magnet link"}
				_ = m.store.MarkHealth(ctx, src.ID, rep.Status, rep.Summary, false)
				return rep, nil, nil
			}
			rep := HealthReport{
				Protocol:     "torrent",
				Status:       "healthy",
				Streamable:   true,
				FileName:     mag.Name,
				WebSeedCount: len(mag.WebSeeds),
				Summary:      fmt.Sprintf("Magnet ready (%d trackers, %d web-seeds)", len(mag.Trackers), len(mag.WebSeeds)),
			}
			_ = m.store.MarkHealth(ctx, src.ID, rep.Status, rep.Summary, true)
			return rep, nil, nil
		}
		if m.deps.FetchRemoteBlob == nil {
			return HealthReport{Protocol: "torrent", Status: "unknown", Summary: "Torrent fetch unavailable"}, nil, nil
		}
		raw, mag, err := m.deps.FetchRemoteBlob(ctx, "torrent", uri)
		if err != nil {
			return m.failedFetchReport(ctx, src, "Could not fetch .torrent: ", err), nil, nil
		}
		if len(raw) == 0 && strings.HasPrefix(strings.ToLower(strings.TrimSpace(mag)), "magnet:?") {
			parsedMag, merr := torrent.ParseMagnet(strings.TrimSpace(mag))
			if merr != nil {
				rep := HealthReport{Protocol: "torrent", Status: "dead", Summary: "Invalid magnet redirect"}
				_ = m.store.MarkHealth(ctx, src.ID, rep.Status, rep.Summary, false)
				return rep, nil, nil
			}
			rep := HealthReport{
				Protocol:     "torrent",
				Status:       "healthy",
				Streamable:   true,
				FileName:     parsedMag.Name,
				WebSeedCount: len(parsedMag.WebSeeds),
				Summary:      fmt.Sprintf("Magnet ready (%d trackers, %d web-seeds)", len(parsedMag.Trackers), len(parsedMag.WebSeeds)),
			}
			_ = m.store.MarkHealth(ctx, src.ID, rep.Status, rep.Summary, true)
			return rep, nil, nil
		}
		mi, err := torrent.ParseMetaInfo(raw)
		if err != nil {
			rep := HealthReport{Protocol: "torrent", Status: "dead", Summary: "Invalid .torrent file"}
			_ = m.store.MarkHealth(ctx, src.ID, rep.Status, rep.Summary, false)
			return rep, nil, nil
		}
		rep := ProbeTorrentHealth(mi, 0)
		_ = m.store.MarkHealth(ctx, src.ID, rep.Status, rep.Summary, rep.Streamable)
		return rep, raw, nil
	default:
		return HealthReport{Status: "unknown", Summary: "Unsupported protocol"}, nil, nil
	}
}

// PromoteToLibrary promotes an active on-demand session into a permanent Library download,
// transferring already-cached verified torrent pieces without re-downloading them.
func (m *Manager) PromoteToLibrary(ctx context.Context, sessionID string) (int64, error) {
	sess, err := m.GetSessionAny(sessionID)
	if err != nil {
		return 0, err
	}
	sess.promoteMu.Lock()
	defer sess.promoteMu.Unlock()
	if sess.promoted.Load() {
		return sess.promotedDownloadID, nil
	}
	var dlID int64
	switch sess.Source.Protocol {
	case "torrent":
		if m.deps.PromoteTorrent == nil || sess.btSess == nil {
			return 0, errors.New("torrent promotion is not available")
		}
		dlID, err = m.deps.PromoteTorrent(ctx, sess.Source, sess.btSess.MetaInfo(), func(idx int) ([]byte, bool) {
			b, gerr := sess.cache.Get(int64(idx))
			return b, gerr == nil
		})
	case "usenet":
		if m.deps.PromoteUsenet == nil {
			return 0, errors.New("Usenet promotion is not available")
		}
		dlID, err = m.deps.PromoteUsenet(ctx, sess.Source, sess.rawNZB)
	default:
		return 0, errors.New("unsupported protocol")
	}
	if err != nil {
		return 0, err
	}
	sess.promotedDownloadID = dlID
	sess.promoted.Store(true)
	if sess.Source.ID > 0 {
		_ = m.store.MarkPromoted(ctx, sess.Source.ID, dlID)
	}
	return dlID, nil
}

// GetSession returns an active session owned by userID (or any session if isOwner).
func (m *Manager) GetSession(id string, userID int64, isOwner bool) (*ActiveSession, error) {
	m.mu.Lock()
	s, ok := m.sessions[id]
	m.mu.Unlock()
	if !ok || (!isOwner && s.UserID != userID) {
		return nil, ErrStreamNotFound
	}
	s.Touch()
	return s, nil
}

// GetSessionAny looks up an active session by id.
func (m *Manager) GetSessionAny(id string) (*ActiveSession, error) {
	m.mu.Lock()
	s, ok := m.sessions[id]
	m.mu.Unlock()
	if !ok {
		return nil, ErrStreamNotFound
	}
	return s, nil
}

// StopSession terminates a session and cleans its rolling cache.
func (m *Manager) StopSession(id string, userID int64, isOwner bool) error {
	m.mu.Lock()
	s, ok := m.sessions[id]
	if !ok || (!isOwner && s.UserID != userID) {
		m.mu.Unlock()
		return ErrStreamNotFound
	}
	delete(m.sessions, id)
	m.mu.Unlock()
	slog.Info("ondemand session stopped",
		"session", s.ID, "user", s.Username, "file", s.FileName,
		"age_s", int(time.Since(s.CreatedAt).Seconds()),
		"cache_used_mb", func() int64 {
			if s.cache != nil {
				return s.cache.UsedBytes() >> 20
			}
			return 0
		}())
	s.Close()
	return nil
}

// ReleaseFailedOpen releases one caller's hold on a session when that caller failed or
// disconnected before playback started, closing the session only once no active holders remain.
func (m *Manager) ReleaseFailedOpen(id string, userID int64, isOwner bool) {
	m.mu.Lock()
	s, ok := m.sessions[id]
	if !ok || (!isOwner && s.UserID != userID) {
		m.mu.Unlock()
		return
	}
	s.activeHolders--
	if s.activeHolders > 0 {
		m.mu.Unlock()
		return
	}
	delete(m.sessions, id)
	m.mu.Unlock()
	s.Close()
}

// StopUserSessions terminates every active on-demand session belonging to userID.
func (m *Manager) StopUserSessions(userID int64) int {
	if userID <= 0 {
		return 0
	}
	m.mu.Lock()
	if m.userRevokedGen == nil {
		m.userRevokedGen = make(map[int64]uint64)
	}
	m.userRevokedGen[userID]++
	var doomed []*ActiveSession
	for id, s := range m.sessions {
		if s.UserID == userID {
			doomed = append(doomed, s)
			delete(m.sessions, id)
		}
	}
	m.mu.Unlock()
	for _, s := range doomed {
		s.Close()
	}
	return len(doomed)
}

// StopAllSessions terminates every active on-demand session (used when on-demand is turned off).
func (m *Manager) StopAllSessions() int {
	m.mu.Lock()
	m.globalStopGen++
	doomed := make([]*ActiveSession, 0, len(m.sessions))
	for id, s := range m.sessions {
		doomed = append(doomed, s)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	for _, s := range doomed {
		s.Close()
	}
	return len(doomed)
}

// HasActiveTorrentSession reports whether at least one on-demand torrent stream is open.
func (m *Manager) HasActiveTorrentSession() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s.Source.Protocol == "torrent" {
			return true
		}
	}
	return false
}

// ListSessions returns snapshots of active on-demand sessions visible to userID (all for owner).
// Non-owner snapshots redact VPN IP/country and internal release/protocol metadata.
func (m *Manager) ListSessions(ctx context.Context, userID int64, isOwner bool) []SessionInfo {
	vpn := m.VPNStatus(ctx)
	if !isOwner {
		vpn.PublicIP = ""
		vpn.Country = ""
	}
	m.mu.Lock()
	list := make([]*ActiveSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		if isOwner || s.UserID == userID {
			list = append(list, s)
		}
	}
	m.mu.Unlock()
	out := make([]SessionInfo, 0, len(list))
	for _, s := range list {
		info := s.Snapshot(vpn)
		if !isOwner {
			info.ReleaseTitle = ""
			info.FileName = ""
			info.Protocol = ""
			info.Peers = 0
			info.Seeds = 0
			info.WebSeeds = 0
			info.CacheUsedMB = 0
			info.CacheCapMB = 0
			info.DownloadRate = 0
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (m *Manager) reapLoop() {
	defer m.wg.Done()
	tick := time.NewTicker(sessionReapInterval)
	defer tick.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-tick.C:
			cutoff := time.Now().Add(-defaultSessionIdleTimeout).UnixNano()
			var stale []*ActiveSession
			m.mu.Lock()
			for id, s := range m.sessions {
				if s.lastActive.Load() < cutoff {
					stale = append(stale, s)
					delete(m.sessions, id)
				}
			}
			m.mu.Unlock()
			for _, s := range stale {
				slog.Warn("ondemand idle session reaped",
					"session", s.ID, "user", s.Username, "file", s.FileName,
					"idle_s", int(time.Since(time.Unix(0, s.lastActive.Load())).Seconds()))
				s.Close()
			}
		}
	}
}

// Shutdown closes all active on-demand sessions, sweeps rolling caches, and stops the loopback server.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	close(m.stopCh)
	all := make([]*ActiveSession, 0, len(m.sessions))
	for id, s := range m.sessions {
		all = append(all, s)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	for _, s := range all {
		s.Close()
	}
	m.wg.Wait()
	_ = m.loopback.Close()
}

package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/vibarr/vibarr/internal/activity"
	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/blacklist"
	"github.com/vibarr/vibarr/internal/bridge"
	"github.com/vibarr/vibarr/internal/calendar"
	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/connect"
	"github.com/vibarr/vibarr/internal/creators"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/desktopbrowser"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/email"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/exchange"
	"github.com/vibarr/vibarr/internal/hunt"
	"github.com/vibarr/vibarr/internal/importer"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/iptv"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/logring"
	"github.com/vibarr/vibarr/internal/mcp"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/ondemand"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/ratelimit"
	"github.com/vibarr/vibarr/internal/recovery"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/scanner"
	"github.com/vibarr/vibarr/internal/scheduler"
	"github.com/vibarr/vibarr/internal/sports"
	"github.com/vibarr/vibarr/internal/tv"
	"github.com/vibarr/vibarr/internal/unpack"
	"github.com/vibarr/vibarr/internal/vpn"
	"github.com/vibarr/vibarr/internal/web"
	"github.com/vibarr/vibarr/internal/webhooks"
	"github.com/vibarr/vibarr/internal/worker"
	"io"
	"log"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// RouteSpec records how a registered route authenticates its caller.
type RouteSpec struct {
	Pattern string
	Public  bool
	Access  RouteAccess
}

// RouteAccess names the gate in front of a route.
type RouteAccess string

const (
	AccessPublic RouteAccess = "public" // no sign-in
	AccessUser   RouteAccess = "user"   // any signed-in account; the handler narrows by role
	AccessOwner  RouteAccess = "owner"  // owner session or owner API key with the admin scope
	AccessDevice RouteAccess = "device" // paired watch device token or a signed playback link
	AccessPeer   RouteAccess = "peer"   // library exchange peer token
	AccessToken  RouteAccess = "token"  // the handler checks its own signed or revocable token
)

type Server struct {
	cfg          *config.Config
	db           *db.Manager
	auth         *auth.Service
	events       *events.Bus
	activity     *activity.Service
	logs         *logring.Ring
	logMgr       *logring.Manager
	hosting      *hostingState
	cloudflare   *cloudflareState
	loginRL      *loginRateLimiter
	inviteRL     *loginRateLimiter
	setupRL      *loginRateLimiter
	exchangeRL   *loginRateLimiter
	connectRL    *loginRateLimiter
	pollRL       *ratelimit.Buckets
	pollIPRL     *ratelimit.Buckets
	setupInitMu  sync.Mutex
	setupTokenMu sync.RWMutex
	setupToken   string
	authModeMu   sync.RWMutex
	authMode     string
	jobs         *jobs.Queue
	movies       *movies.Service
	tv           *tv.Service
	calendar     *calendar.Service
	hunt         *hunt.Service
	profiles     *decision.Store
	importer     *importer.Service
	sports       *sports.Service
	creators     *creators.Service
	iptv         *iptv.Service
	iptvSlots    *iptv.ViewerSlots
	exchange     *exchange.Service
	connect      *connect.Service
	cleanup      *cleanup.Service
	library      *library.Service
	scheduler    *scheduler.Engine
	transcoder   *media.TranscodeStore
	downloads    *downloads.Service
	vpnGuard     *vpn.Guard
	indexers     *indexers.Service
	requests     *requests.Service
	bridge       *bridge.Service
	webhooks     *webhooks.Service
	email        *email.Service
	blacklist    *blacklist.Service
	apps         *apps.Service
	worker       *worker.Engine
	meta         *metadata.Client
	mcp          *mcp.Handler
	mux          *http.ServeMux
	csrf         *http.CrossOriginProtection
	routes       []RouteSpec

	scanMu                 sync.Mutex
	restoreMu              sync.Mutex
	recoveryOnce           sync.Once
	recoverySvc            *recovery.Service
	maint                  MaintenanceGate
	exportLinks            exportLinkStore
	eventStreamMu          sync.Mutex
	eventStreams           map[int64]int
	playerStreamsMu        sync.Mutex
	playerStreams          map[int64]int
	playerStreamSem        chan struct{}
	subtitleSem            chan struct{}
	peerSubtitleSem        chan struct{}
	peerCatalogMu          sync.Mutex
	peerCatalogBusy        map[int64]bool
	remuxSem               chan struct{}
	liveTranscode          *player.LiveTranscodeManager
	ondemand               *ondemand.Manager
	ondemandCoolOff        *publicIPCoolOff
	onDemandProbeMu        sync.Mutex
	onDemandProbeUsers     map[int64]bool
	onDemandProbeSem       chan struct{}
	desktopBrowser         *desktopbrowser.Manager
	watchSessions          watchSessionTable
	backupKDF              backup.KDFParams
	progressMu             sync.Mutex
	progressThrottle       map[string]progressStamp
	watchIDMu              sync.RWMutex
	watchIDIndex           map[string]localWatchTarget
	watchMissMu            sync.Mutex
	watchMissCache         map[string]time.Time
	watchIndexMu           sync.Mutex
	watchRebuildMu         sync.Mutex
	watchIndexFingerprint  string
	watchIndexContentHash  string
	watchIndexMainDir      string
	watchIndexMainRootID   string
	watchIndexRootDirs     map[string]string
	watchIndexSyncedAt     time.Time
	watchIndexLastDiskSync time.Time
	watchIndexLastAsyncAt  time.Time
	watchIndexRefreshDone  chan struct{}
	watchIndexGenLoaded    atomic.Bool
	watchIndexGen          atomic.Int64
	watchPersistedHits     atomic.Int64
	watchRebuildCount      atomic.Int64
	peerIndexMu            sync.Mutex
	peerIndexSyncMu        sync.Mutex
	peerIndexSyncedAt      time.Time
	peerIndexWarm          bool
	peerIndexRefreshing    bool
	tvSyncMu               sync.RWMutex
	tvSyncSrc              tv.SyncSource
	tvSyncSem              chan struct{}
	tvSyncWG               sync.WaitGroup
	tvSyncCtx              context.Context
	tvSyncCancel           context.CancelFunc
	tvSyncDraining         bool
	movieSyncMu            sync.RWMutex
	movieSyncSrc           movies.MetaSource
	queueSnapMu            sync.Mutex
	queueSnap              unifiedQueueSnapshot
	queueSnapInFlight      chan struct{}
	queueSnapGen           uint64
	libScanBusy            atomic.Bool
	libScanMu              sync.Mutex
	libScanLast            scanner.RefreshResult
	libScanLastAt          time.Time
	remoteAccess           *remoteAccessState
	photoCache             photoScanCache
}

func NewServer(cfg *config.Config, dbm *db.Manager, authSvc *auth.Service, bus *events.Bus, queue *jobs.Queue) *Server {
	movieSvc := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	calSvc := calendar.NewService(dbm)
	dlSvc := downloads.NewService(dbm)
	dlSvc.SetEvents(bus)
	dlSvc.SetProtocolPolicy(func(ctx context.Context, proto string) error {
		mode, _ := downloads.EffectiveDownloadMode(ctx, dbm)
		if !downloads.WorkspaceAllowsProtocol(mode, downloads.EffectiveStackMode(ctx, dbm), proto) {
			return &downloads.ProtocolDisabledError{Protocol: proto}
		}
		return nil
	})
	vpnGuard := vpn.NewGuard(dbm, bus, movieSvc)
	vpnGuard.SetOnForwardedPort(func(ctx context.Context, port int) {
		if mode, _ := downloads.EffectiveDownloadMode(ctx, dbm); !downloads.ModeAllowsProtocol(mode, "torrent") {
			return
		}
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		results, err := dlSvc.SyncTorrentPorts(pctx, 0, port)
		if err != nil {
			slog.Warn("automatic VPN forwarded-port sync had errors; will retry on next probe", "port", port, "err", err)
			vpnGuard.ResetLastForwardedPort()
		}
		for _, r := range results {
			if r.Updated && bus != nil {
				_, _ = bus.Publish(pctx, "vpn.port_synced", map[string]any{
					"client": r.ClientName, "port": r.Port, "updated": r.Updated, "auto": true,
				}, "vpn", strconv.FormatInt(r.ClientID, 10))
			}
		}
	})
	vpnGuard.SetOnTunnelLost(func(ctx context.Context) {
		pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		// The built-in engine stops its own traffic while the tunnel is down and resumes after,
		// so it is never paused here: a pause would outlast the outage.
		if err := dlSvc.PauseExternalTorrentClients(pctx); err != nil {
			slog.Warn("VPN tunnel down: pausing torrent clients had errors", "err", err)
		}
	})
	vpnGuard.SetActivityCheck(dlSvc.BuiltInTorrentActive)
	dlSvc.SetTorrentGate(vpnGuard)
	dlSvc.SetBuiltInTorrentConfigDir(cfg.ConfigDir)
	dlSvc.SetBuiltInTorrentVPNCheck(vpnGuard.TunnelUp)
	dlSvc.SetBuiltInTorrentVPNForced(vpnGuard.KillSwitchOn)
	dlSvc.SetBuiltInTorrentIncomingAddrCheck(vpn.LocalAddrMatchesDefaultRoute)
	indexerSvc := indexers.NewService(dbm, movieSvc)
	huntSvc := hunt.NewService(dbm, indexerSvc, dlSvc, movieSvc, tvSvc, hunt.NewStore(15*time.Minute, 500))
	huntSvc.SetEvents(bus)
	sportsSvc := sports.NewService(dbm, indexerSvc, dlSvc)
	creatorSvc := creators.NewService(dbm)
	cleanupSvc := cleanup.NewService(dbm)
	transcodeStore := media.NewTranscodeStore(dbm)
	schedEng := scheduler.New(dbm, bus, time.Local)
	if err := schedEng.SeedDefaults(context.Background()); err != nil {
		log.Printf("[api] scheduler seed error: %v", err)
	}
	reqSvc := requests.NewService(dbm, movieSvc, tvSvc)
	bridgeSvc := bridge.NewService(movieSvc, tvSvc, indexerSvc)
	webhookSvc := webhooks.NewService(dbm, movieSvc)
	emailSvc := email.NewService(dbm, movieSvc)
	webhookSvc.SetEmailSender(emailSvc.SendAutomationNotification)
	blacklistSvc := blacklist.NewService(dbm)
	appsSvc := apps.NewService(dbm)
	workerEng := worker.NewEngine(dbm, queue, bus, indexerSvc, webhookSvc, dlSvc, cfg.ConfigDir)
	workerEng.SetEmail(emailSvc)
	workerEng.SetCreators(creatorSvc)
	workerEng.SetHunt(huntSvc)
	workerEng.SetScheduler(schedEng, cleanupSvc)
	workerEng.SetTranscoder(transcodeStore, media.DefaultRunner())
	metaClient := metadata.NewClient(dbm, movieSvc)
	reqSvc.LookupTitle = func(ctx context.Context, mediaType string, tmdbID int64) (string, int, bool, error) {
		hit, err := metaClient.LookupByID(ctx, mediaType, tmdbID)
		if err != nil || hit == nil {
			return "", 0, false, err
		}
		return hit.Title, hit.Year, true, nil
	}
	cop := http.NewCrossOriginProtection()
	if rawOrigins := strings.TrimSpace(os.Getenv("VIBARR_TRUSTED_ORIGINS")); rawOrigins != "" {
		for _, o := range strings.Split(rawOrigins, ",") {
			if tr := strings.TrimSpace(o); tr != "" {
				_ = cop.AddTrustedOrigin(tr)
			}
		}
	}
	logMgr := logring.NewManager(dbm, logring.Default(), cfg.ConfigDir)
	hs := newHostingState(cfg.BaseURL, os.Getenv("VIBARR_TRUSTED_ORIGINS"))
	hs.loadFromDB(context.Background(), dbm.Main)
	s := &Server{
		cfg:                cfg,
		db:                 dbm,
		auth:               authSvc,
		events:             bus,
		activity:           activity.NewService(dbm),
		logs:               logring.Default(),
		logMgr:             logMgr,
		hosting:            hs,
		loginRL:            newLoginRateLimiter(),
		inviteRL:           newLoginRateLimiter(),
		setupRL:            newLoginRateLimiter(),
		exchangeRL:         newLoginRateLimiter(),
		connectRL:          newLoginRateLimiter(),
		authMode:           "login",
		jobs:               queue,
		movies:             movieSvc,
		tv:                 tvSvc,
		calendar:           calSvc,
		hunt:               huntSvc,
		profiles:           decision.NewStore(dbm),
		sports:             sportsSvc,
		creators:           creatorSvc,
		iptv:               iptv.NewService(dbm, cfg.ConfigDir),
		iptvSlots:          iptv.NewViewerSlots(),
		exchange:           exchange.NewService(dbm),
		connect:            connect.NewService(dbm),
		cleanup:            cleanupSvc,
		scheduler:          schedEng,
		transcoder:         transcodeStore,
		downloads:          dlSvc,
		vpnGuard:           vpnGuard,
		indexers:           indexerSvc,
		requests:           reqSvc,
		bridge:             bridgeSvc,
		webhooks:           webhookSvc,
		email:              emailSvc,
		blacklist:          blacklistSvc,
		apps:               appsSvc,
		worker:             workerEng,
		meta:               metaClient,
		mux:                http.NewServeMux(),
		csrf:               cop,
		backupKDF:          backup.DefaultKDF,
		playerStreams:      map[int64]int{},
		playerStreamSem:    make(chan struct{}, playerMaxStreamsGlobal),
		subtitleSem:        make(chan struct{}, playerMaxConcurrentSubtitles),
		peerSubtitleSem:    make(chan struct{}, 2),
		peerCatalogBusy:    map[int64]bool{},
		remuxSem:           make(chan struct{}, 2),
		liveTranscode:      player.NewLiveTranscodeManager(player.LiveManagerConfig{BaseDir: playbackTempDir(cfg.ConfigDir, diagnostics.FreeBytes)}),
		ondemandCoolOff:    newPublicIPCoolOff(),
		onDemandProbeUsers: map[int64]bool{},
		onDemandProbeSem:   make(chan struct{}, 2),
		desktopBrowser:     desktopbrowser.NewManager(cfg.ConfigDir),
		progressThrottle:   map[string]progressStamp{},
		tvSyncSrc:          metaClient,
		tvSyncSem:          make(chan struct{}, 4),
		movieSyncSrc:       &metaMovieAdapter{c: metaClient},
	}
	s.pollRL, s.pollIPRL = newPairPollLimiters()
	s.initOnDemandManager()
	reqSvc.OnApprovedAdd = s.requestApprovedAsync
	reqSvc.OnApprovedAddWithScope = s.requestApprovedWithScopeAsync
	s.mcp = mcp.NewHandler(mcp.Deps{
		Cfg:              cfg,
		DB:               dbm,
		Auth:             authSvc,
		Movies:           movieSvc,
		TV:               tvSvc,
		Sports:           sportsSvc,
		Creators:         creatorSvc,
		Downloads:        dlSvc,
		Indexers:         indexerSvc,
		Jobs:             queue,
		Events:           bus,
		Scheduler:        schedEng,
		Cleanup:          cleanupSvc,
		Transcodes:       transcodeStore,
		VPNGuard:         vpnGuard,
		Worker:           workerEng,
		Requests:         reqSvc,
		Blacklist:        blacklistSvc,
		Metadata:         metaClient,
		Calendar:         calSvc,
		Apps:             appsSvc,
		MediaDir:         s.configuredMediaDirCtx,
		LibraryRoots:     s.mcpLibraryRoots,
		VisibleTitleIDs:  s.visibleTitleIDs,
		ContinueWatching: func(ctx context.Context, u *auth.User) (any, error) { return s.continueWatchingForUser(ctx, u) },
		Doctor:           func(ctx context.Context) any { return s.runDoctor(ctx) },
		ForwardApproved:  s.forwardApprovedRequestToApps,
		AppsQueue:        s.correlatedAppsQueue,
		TryLockScan:      s.scanMu.TryLock,
		UnlockScan:       s.scanMu.Unlock,

		MemberRequestsEnabled: s.effectiveMemberRequestsEnabled,
	})
	s.library = library.New(dbm, library.Options{
		MainPath:       s.configuredMediaDirCtx,
		ProtectedPaths: s.libraryProtectedPaths,
		CurrentStaging: s.configuredStagingDirCtx,
	})
	if err := s.library.EnsureSeeded(context.Background()); err != nil {
		slog.Warn("library folders could not be prepared", "err", err)
	}
	cleanupSvc.SetRootResolver(s.library)
	s.importer = importer.New(dbm, dlSvc, bus, importer.Config{
		StagingDir: s.configuredStagingDirCtx,
		MediaDir:   s.importMediaDirCtx,
		MediaRoot:  s.importMediaRootCtx,
		PathMaps:   s.configuredPathMaps,
		LowDisk:    func() bool { return workerEng.Snapshot().LowDiskBrakeOn },
	}, importer.Options{
		StableFor:          60 * time.Second,
		VerifyMediaHeaders: true,
	})
	if s.hunt != nil {
		s.hunt.SetLowDiskCheck(func() bool { return workerEng.Snapshot().LowDiskBrakeOn })
	}
	workerEng.SetImporter(s.importer)
	workerEng.SetPathResolver(func(ctx context.Context) (string, string) {
		return s.configuredStagingDirCtx(ctx), s.configuredMediaDirCtx(ctx)
	})
	s.bridge.SetLibrary(dbm, s.bridgeLibraryRoots, s.profiles.ListAll)
	s.loadAuthModeFromDB(context.Background())
	s.applyConfiguredTimezone(context.Background())
	s.auth.SetFallbackResolver(s.resolveAuthMode)
	s.auth.SetDefaultGraceDaysProvider(s.DefaultSupporterGraceDays)
	s.connect.SetGraceResolver(s.auth.EffectiveGraceDays)
	s.registerQueueGuardReplacementHook()
	s.registerRoutes()
	s.syncUnpackToolDirs(context.Background())
	s.initSetupToken(context.Background())
	s.markExistingInstallSetUp(context.Background())
	return s
}

// markExistingInstallSetUp records setup as finished for an install that already has an owner
// account, so the rules that apply after setup also hold for installs made before it was recorded.
func (s *Server) markExistingInstallSetUp(ctx context.Context) {
	if s.db == nil || s.isSetupCompleted(ctx) {
		return
	}
	var owners int
	if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE role = 'owner'").Scan(&owners); err != nil || owners == 0 {
		return
	}
	if err := s.writeGeneralSettings(ctx, map[string]any{"setup_completed": true}); err != nil {
		slog.Warn("could not record that setup is finished", "error", err)
	}
}

// initSetupToken generates an in-memory one-time setup token when no owner account exists yet.
// Whoever creates the owner account must present it, wherever they connect from.
func (s *Server) initSetupToken(ctx context.Context) {
	hasUser, err := s.auth.HasAnyUser(ctx)
	if err != nil || hasUser {
		s.clearSetupToken()
		return
	}
	tok := strings.TrimSpace(os.Getenv("VIBARR_SETUP_TOKEN"))
	if tok != "" && len(tok) < 16 {
		log.Printf("[auth] ignoring VIBARR_SETUP_TOKEN shorter than 16 characters; generating a random one-time setup token")
		tok = ""
	}
	if tok == "" {
		var raw [16]byte
		if _, err := rand.Read(raw[:]); err != nil {
			log.Printf("[auth] failed to generate one-time setup token: %v", err)
			return
		}
		tok = hex.EncodeToString(raw[:])
	}
	s.setupTokenMu.Lock()
	s.setupToken = tok
	s.setupTokenMu.Unlock()
	slog.Info("first-run setup pending: to create the owner account, use the one-time setup token shown in the server console output (for Docker: docker logs) or set VIBARR_SETUP_TOKEN")
	fmt.Fprintf(setupTokenConsole, "[auth] One-time Setup Token for creating the owner account: %s\n", tok)
}

// ensureSetupToken makes a token when none exists, one request at a time, so the token printed
// last is always the one that works.
func (s *Server) ensureSetupToken(ctx context.Context) {
	s.setupInitMu.Lock()
	defer s.setupInitMu.Unlock()
	if s.SetupToken() == "" {
		s.initSetupToken(ctx)
	}
}

// setupTokenConsole receives the one-time setup token. It is written there directly, never through
// the logger, so the token stays out of the Live Logs page, the log file and remote log servers.
var setupTokenConsole io.Writer = os.Stderr

func (s *Server) clearSetupToken() {
	s.setupTokenMu.Lock()
	s.setupToken = ""
	s.setupTokenMu.Unlock()
}

// SetupToken returns the active in-memory one-time setup token (empty once an owner exists).
func (s *Server) SetupToken() string {
	s.setupTokenMu.RLock()
	tok := s.setupToken
	s.setupTokenMu.RUnlock()
	return tok
}

func (s *Server) verifySetupToken(candidate string) bool {
	expected := s.SetupToken()
	candidate = strings.TrimSpace(candidate)
	if expected == "" || len(candidate) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(expected)) == 1
}

func (s *Server) getAuthMode() string {
	s.authModeMu.RLock()
	m := s.authMode
	s.authModeMu.RUnlock()
	if m == "" {
		return "login"
	}
	return m
}

func (s *Server) setAuthMode(m string) {
	switch m {
	case "login", "local_bypass", "no_auth", "proxy_auth":
	default:
		m = "login"
	}
	s.authModeMu.Lock()
	s.authMode = m
	s.authModeMu.Unlock()
}

func (s *Server) loadAuthModeFromDB(ctx context.Context) {
	mode := "login"
	if s.db != nil && s.db.Main != nil {
		var raw string
		if err := s.db.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'auth_mode'").Scan(&raw); err == nil && raw != "" {
			var m string
			if json.Unmarshal([]byte(raw), &m) == nil {
				mode = m
			}
		}
	}
	s.setAuthMode(mode)
}

// resolveAuthMode enforces proxy_auth (peer-gated ForwardAuth header) and local_bypass (direct LAN only).
// API keys and session cookies are always checked first by auth.Service.Require as break-glass paths.
func (s *Server) resolveAuthMode(r *http.Request) (*auth.User, error) {
	if u := s.cloudflareIdentity(r); u != nil {
		return u, nil
	}
	mode := s.getAuthMode()
	switch mode {
	case "proxy_auth":
		if os.Getenv("VIBARR_DISABLE_PROXY_AUTH") == "1" {
			return nil, nil
		}
		if s.hosting == nil || !s.hosting.isTrustedPeer(r) || s.hosting.hasEmptyOrWideProxies() || !s.isAllowedDirectHost(r) {
			return nil, nil
		}
		hdr := s.hosting.getConfig().ProxyAuthHeader
		if s.straightFromCloudflare(r) {
			if r.Header.Get(hdr) != "" && s.cloudflare != nil {
				s.cloudflare.warnOncePerMinute("a sign-in header that came straight from Cloudflare was ignored; "+
					"if your own sign-in proxy stands between Cloudflare and Vibarr, choose the reverse proxy setup on the Cloudflare page",
					"sign_in_header_from_tunnel")
			}
			return nil, nil
		}
		if !allowedProxyAuthHeaders[hdr] {
			return nil, nil
		}
		vals := r.Header.Values(hdr)
		if len(vals) != 1 {
			return nil, nil
		}
		uname, ok := validateProxyAuthUsername(vals[0])
		if !ok {
			return nil, nil
		}
		u, err := s.auth.LookupActiveUserByUsername(r.Context(), uname)
		if err != nil {
			return nil, err
		}
		u.AuthMethod = "proxy"
		return u, nil

	case "local_bypass":
		if !s.isDirectLocalLANRequest(r) || peerIsThisMachine(r) || isHouseholdBrowser(r) {
			return nil, nil
		}
		return s.auth.LookupLocalBypassUser(r.Context())

	case "no_auth":
		// Reject DNS rebinding from untrusted external hostnames even over loopback or trusted peers.
		if !s.isAllowedDirectHost(r) {
			return nil, nil
		}
		return s.auth.LookupNoAuthOwner(r.Context())

	default:
		return nil, nil
	}
}

// straightFromCloudflare reports a request that Cloudflare handed over with no sign-in proxy in
// between. Cloudflare passes on every header the visitor sent, so a sign-in header on such a
// request proves nothing. With the "proxied" setup a proxy of the owner's own stands between,
// unless the connection itself comes from Cloudflare (a forwarded port).
func (s *Server) straightFromCloudflare(r *http.Request) bool {
	if r.Header.Get("CF-Ray") == "" && r.Header.Get("CF-Connecting-IP") == "" {
		return false
	}
	if s.cloudflare == nil {
		return true
	}
	cfg, _, ranges := s.cloudflare.snapshot()
	peer, ok := parseRemoteAddr(r.RemoteAddr)
	return cfg.Setup != cfSetupProxied || !ok || ranges.contains(peer)
}

// peerIsThisMachine reports whether the connection comes from one of this machine's own addresses.
// A tunnel or forwarder running here looks the same, so such a peer is not proof of being at home.
func peerIsThisMachine(r *http.Request) bool {
	peer, ok := parseRemoteAddr(r.RemoteAddr)
	if !ok {
		return false
	}
	return peer.IsLoopback() || isOwnInterfaceAddr(peer)
}

// isOwnInterfaceAddr reports whether addr belongs to this machine; when that cannot be told it says yes.
func isOwnInterfaceAddr(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	addrs, err := localInterfaceAddrs()
	if err != nil {
		return true
	}
	for _, a := range addrs {
		if ipn, isNet := a.(*net.IPNet); isNet {
			if ip, valid := netip.AddrFromSlice(ipn.IP); valid && ip.Unmap() == addr {
				return true
			}
		}
	}
	return false
}

func (s *Server) Importer() *importer.Service { return s.importer }

func (s *Server) Connect() *connect.Service { return s.connect }

func (s *Server) VPNGuard() *vpn.Guard { return s.vpnGuard }

func (s *Server) Calendar() *calendar.Service { return s.calendar }

// SetRequestTitleLookup overrides the TMDB title lookup used when a title is requested or added.
func (s *Server) SetRequestTitleLookup(fn func(ctx context.Context, mediaType string, tmdbID int64) (string, int, bool, error)) {
	if s.requests != nil {
		s.requests.LookupTitle = fn
	}
}

func (s *Server) Handler() http.Handler {
	routes := s.maint.Wrap(compressResponses(s.mux))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Baseline browser hardening on every response: no MIME sniffing, no Referer (which can
		// carry in-app paths) sent to other sites, and no framing by another origin (clickjacking).
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), usb=()")
		if r.TLS != nil || (s.hosting != nil && s.hosting.shouldUseSecureCookie(r, false)) {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		// Strip spoofed proxy-auth headers if request did not come from a trusted reverse proxy.
		if s.hosting != nil && !s.hosting.isTrustedPeer(r) {
			r.Header.Del("Remote-User")
			r.Header.Del("X-Authentik-Username")
			r.Header.Del("X-Forwarded-User")
		}
		// Optional reverse-proxy subpath BaseURL stripping (e.g. /vibarr/api/... -> /api/...)
		if s.hosting != nil {
			if base := s.hosting.getConfig().BaseURL; base != "" && strings.HasPrefix(r.URL.Path, base) {
				rest := strings.TrimPrefix(r.URL.Path, base)
				if rest == "" {
					// Redirect exact /vibarr -> /vibarr/ on GET/HEAD so relative ./assets/ resolve cleanly.
					if r.Method == http.MethodGet || r.Method == http.MethodHead {
						loc := base + "/"
						if r.URL.RawQuery != "" {
							loc += "?" + r.URL.RawQuery
						}
						http.Redirect(w, r, loc, http.StatusPermanentRedirect)
						return
					}
					r2 := r.Clone(r.Context())
					r2.URL.Path = "/"
					r2.URL.RawPath = ""
					r = r2
				} else if strings.HasPrefix(rest, "/") {
					r2 := r.Clone(r.Context())
					r2.URL.Path = rest
					// Keep the escaped form in sync, otherwise an encoded segment (e.g. %2F inside an
					// {id}) is silently decoded into extra path segments once the prefix is gone.
					r2.URL.RawPath = ""
					if raw := r.URL.RawPath; raw != "" && strings.HasPrefix(raw, base+"/") {
						r2.URL.RawPath = strings.TrimPrefix(raw, base)
					}
					r = r2
				}
			}
		}
		w = s.watchRemoteVisit(w, r)
		if !s.cloudflareGuard(w, r) {
			return
		}
		// Enforce administrator Docker/environment feature locks at the HTTP boundary.
		if s.cfg.Features.DisableMCP && (r.URL.Path == "/api/v1/mcp" || strings.HasPrefix(r.URL.Path, "/api/v1/mcp/")) {
			writeError(w, http.StatusForbidden, "MCP server is disabled by server environment configuration (VIBARR_DISABLE_MCP)")
			return
		}
		if s.cfg.Features.DisableExchange && (strings.HasPrefix(r.URL.Path, "/api/v1/exchange/") || (strings.HasPrefix(r.URL.Path, "/api/v1/watch/v1/") && strings.TrimSpace(r.URL.Query().Get("peer_id")) != "")) {
			writeError(w, http.StatusForbidden, "Library Exchange is disabled by server environment configuration (VIBARR_DISABLE_EXCHANGE)")
			return
		}
		if s.cfg.Features.DisableIPTV && (strings.HasPrefix(r.URL.Path, "/api/v1/iptv/") || strings.HasPrefix(r.URL.Path, "/api/v1/player/iptv/")) {
			writeError(w, http.StatusForbidden, "Live TV (IPTV) is disabled by server environment configuration (VIBARR_DISABLE_IPTV)")
			return
		}
		lang := strings.TrimSpace(r.URL.Query().Get("lang"))
		if lang == "" {
			lang = strings.TrimSpace(r.Header.Get("X-Vibarr-Lang"))
		}
		if lang != "" {
			r = r.WithContext(metadata.WithLanguage(r.Context(), lang))
		}
		limitBodyRead(w, r)
		// API answers depend on who is signed in: neither the browser nor a caching proxy may keep
		// them. A handler that serves cacheable content sets its own policy.
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		csrf := s.csrf
		if s.hosting != nil && s.hosting.getCSRF() != nil {
			csrf = s.hosting.getCSRF()
		}
		csrf.Handler(routes).ServeHTTP(w, r)
	})
}

func (s *Server) LogsRing() *logring.Ring { return s.logs }

func (s *Server) Routes() []RouteSpec { return s.routes }

func (s *Server) Worker() *worker.Engine { return s.worker }

func (s *Server) Downloads() *downloads.Service { return s.downloads }

func (s *Server) Hunt() *hunt.Service { return s.hunt }

func (s *Server) MCPHandler() *mcp.Handler { return s.mcp }

func (s *Server) SetBackupKDF(k backup.KDFParams) { s.backupKDF = k }

const defaultMaxBodyBytes int64 = 1 << 20

func isLargeUploadPattern(pattern string) bool {
	return strings.HasSuffix(pattern, "/system/backups/verify") ||
		strings.HasSuffix(pattern, "/system/backups/restore")
}

func withBodyCap(pattern string, fn http.HandlerFunc) http.HandlerFunc {
	if isLargeUploadPattern(pattern) {
		return fn
	}
	limit := defaultMaxBodyBytes
	if c := iptvBodyCap(pattern); c > 0 {
		limit = c
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		fn(w, r)
	}
}

func (s *Server) handlePublic(pattern string, fn http.HandlerFunc) {
	s.routes = append(s.routes, RouteSpec{Pattern: pattern, Public: true, Access: AccessPublic})
	s.mux.HandleFunc(pattern, withBodyCap(pattern, fn))
}

// handleToken registers a route that never takes a session or API key: the handler itself
// checks the signed or revocable token in the request.
func (s *Server) handleToken(pattern string, fn http.HandlerFunc) {
	s.routes = append(s.routes, RouteSpec{Pattern: pattern, Access: AccessToken})
	s.mux.HandleFunc(pattern, fn)
}

func (s *Server) handleAuth(pattern string, fn http.HandlerFunc) {
	s.routes = append(s.routes, RouteSpec{Pattern: pattern, Access: AccessUser})
	s.mux.HandleFunc(pattern, s.auth.Require(s.stopMembersInLockdown(pattern, withBodyCap(pattern, fn))))
}

// lockdownOpenRoutes are what a signed-in member still needs during lockdown: who they are, the
// notice that explains it, and signing out.
var lockdownOpenRoutes = map[string]bool{
	"GET /api/v1/auth/me":             true,
	"POST /api/v1/auth/logout":        true,
	"GET /api/v1/system/announcement": true,
	"GET /api/v1/supporter/public":    true,
}

func (s *Server) stopMembersInLockdown(pattern string, fn http.HandlerFunc) http.HandlerFunc {
	if lockdownOpenRoutes[pattern] {
		return fn
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if u, ok := auth.UserFromContext(r.Context()); (!ok || !u.IsOwner()) && s.isLockdownEnabled(r.Context()) {
			writeLockdownError(w)
			return
		}
		fn(w, r)
	}
}

// hasOwnerPrivilege reports whether u holds full owner/admin authority: an owner session, proxy,
// local_bypass, no_auth, or an owner API key explicitly granted ScopeAdmin.
func hasOwnerPrivilege(u *auth.User) bool {
	if u == nil || !u.IsOwner() {
		return false
	}
	return u.AuthMethod != "api_key" || u.Can(auth.ScopeAdmin)
}

func (s *Server) handleOwner(pattern string, fn http.HandlerFunc) {
	s.routes = append(s.routes, RouteSpec{Pattern: pattern, Access: AccessOwner})
	s.mux.HandleFunc(pattern, s.auth.RequireOwner(withBodyCap(pattern, fn)))
}

func (s *Server) registerRoutes() {
	// ── Explicit Public Allowlist ─────────────────────────────────────────
	s.handlePublic("GET /ping", s.handleHealth)
	s.handlePublic("GET /api/v1/health", s.handleHealth)
	s.handlePublic("GET /api/v1/version", s.handleVersion)
	s.handlePublic("GET /api/v1/auth/status", s.handleAuthStatus)
	s.handlePublic("GET /api/v1/auth/backdrops", s.handleAuthBackdrops)
	s.handlePublic("POST /api/v1/auth/setup", s.handleAuthSetup)
	s.handlePublic("POST /api/v1/auth/login", s.handleAuthLogin)
	s.handlePublic("POST /api/v1/auth/invite/lookup", s.handleLookupInvite)
	s.handlePublic("POST /api/v1/auth/invite/accept", s.handleAcceptInviteWithLockdown)
	s.handlePublic("POST /api/v1/auth/renewal-notify", s.handlePublicRenewalNotify)
	s.handlePublic("POST /api/v1/webhooks/inbound/renewal", s.handleInboundRenewalWebhook)
	s.handlePublic("POST /api/v1/supporter/webhook", s.handleInboundRenewalWebhook)
	s.handlePublic("GET /api/v1/auth/household/profiles", s.handleGetHouseholdProfiles)
	s.handlePublic("POST /api/v1/auth/household/switch", s.handleHouseholdSwitch)
	if s.cfg.DevReset {
		s.handlePublic("POST /api/v1/auth/dev-reset", s.handleDevReset)
	}

	// ── Default-Deny Protected Routes ─────────────────────────────────────
	s.handleAuth("POST /api/v1/auth/logout", s.handleAuthLogout)
	s.handleAuth("GET /api/v1/auth/me", s.handleAuthMe)
	s.handleAuth("POST /api/v1/auth/2fa/setup", s.handle2FASetup)
	s.handleAuth("POST /api/v1/auth/2fa/verify", s.handle2FAVerify)
	s.handleAuth("POST /api/v1/auth/2fa/disable", s.handle2FADisable)
	s.handleAuth("POST /api/v1/auth/recovery-key/generate", s.handleGenerateRecoveryKey)
	s.handleAuth("POST /api/v1/auth/password", s.handleChangeOwnPassword)
	s.handleAuth("POST /api/v1/auth/sessions/revoke-others", s.handleRevokeOtherSessions)
	s.handleAuth("GET /api/v1/auth/preferences", s.handleGetAuthPreferences)
	s.handleAuth("PATCH /api/v1/auth/preferences", s.handlePatchAuthPreferences)
	s.handleAuth("PUT /api/v1/auth/pin", s.handlePutAuthPIN)
	s.handleOwner("POST /api/v1/auth/household/enroll", s.handleEnrollHousehold)
	s.handleOwner("DELETE /api/v1/auth/household/enroll", s.handleUnenrollHousehold)
	s.handleAuth("GET /api/v1/supporter/public", s.handleGetSupporterPublic)
	s.handleOwner("GET /api/v1/supporter/config", s.handleGetSupporterConfig)
	s.handleOwner("PUT /api/v1/supporter/config", s.handlePutSupporterConfig)
	s.handleOwner("POST /api/v1/supporter/webhook/rotate", s.handleRotateSupporterWebhookSecret)
	s.handleAuth("POST /api/v1/supporter/renewal-request", s.handleCreateRenewalRequest)
	s.handleOwner("POST /api/v1/users/{id}/extend", s.handleExtendUserExpiry)
	s.handleAuth("GET /api/v1/system/announcement", s.handleGetSystemAnnouncement)
	s.handleOwner("PUT /api/v1/system/announcement", s.handlePutSystemAnnouncement)
	s.handleOwner("GET /api/v1/security/lockdown", s.handleGetSecurityLockdown)
	s.handleOwner("POST /api/v1/security/lockdown", s.handlePostSecurityLockdown)
	s.registerPasskeyRoutes()
	s.handleOwner("GET /api/v1/auth/api-keys", s.handleListAPIKeys)
	s.handleOwner("POST /api/v1/auth/api-keys", s.handleCreateAPIKey)
	s.handleOwner("DELETE /api/v1/auth/api-keys/{prefix}", s.handleRevokeAPIKey)
	s.handleOwner("GET /api/v1/users", s.handleListUsers)
	s.handleOwner("POST /api/v1/users", s.handleCreateUser)
	s.handleOwner("PATCH /api/v1/users/{id}", s.handleUpdateUser)
	s.handleOwner("DELETE /api/v1/users/{id}", s.handleDeleteUser)
	s.handleOwner("POST /api/v1/users/{id}/password", s.handleSetUserPassword)
	s.handleOwner("POST /api/v1/users/{id}/revoke-sessions", s.handleRevokeUserSessions)
	s.handleOwner("GET /api/v1/users/invites", s.handleListInvites)
	s.handleOwner("POST /api/v1/users/invites", s.handleCreateInvite)
	s.handleOwner("POST /api/v1/users/invites/revoke-all", s.handleRevokeAllInvites)
	s.handleOwner("DELETE /api/v1/users/invites/{id}", s.handleRevokeInvite)
	s.handleOwner("GET /api/v1/users/{id}/allowlist", s.handleListKidAllowlist)
	s.handleOwner("POST /api/v1/users/{id}/allowlist", s.handleAddKidAllowlist)
	s.handleOwner("DELETE /api/v1/users/{id}/allowlist/{entryId}", s.handleDeleteKidAllowlist)
	s.handleOwner("POST /api/v1/users/{id}/title-allowlist", s.handleAddKidTitleAllowlist)
	s.handleOwner("DELETE /api/v1/users/{id}/title-allowlist/{titleId}", s.handleDeleteKidTitleAllowlist)
	s.handleAuth("GET /api/v1/settings", s.handleGetSettings)
	s.handleOwner("PATCH /api/v1/settings", s.handlePatchSettings)
	s.handleOwner("GET /api/v1/settings/workspace/impact", s.handleWorkspaceImpact)
	s.handleAuth("GET /api/v1/dashboard/summary", s.handleDashboardSummary)
	s.handleOwner("GET /api/v1/jobs", s.handleListJobs)
	s.handleOwner("POST /api/v1/jobs", s.handleEnqueueJob)
	s.handleAuth("GET /api/v1/events", s.handleSSEEvents)
	s.handleOwner("POST /api/v1/system/backup", s.handleCreateBackup)
	s.handleOwner("GET /api/v1/system/backups", s.handleListBackups)
	s.handleOwner("POST /api/v1/system/backups/export", s.handleExportEncryptedBackup)
	s.handleOwner("POST /api/v1/system/backups/verify", s.handleVerifyEncryptedBackup)
	s.handleOwner("POST /api/v1/system/backups/restore", s.handleRestoreEncryptedBackup)
	s.registerBackupDownloadRoutes()
	s.handleOwner("GET /api/v1/system/worker", s.handleWorkerStatus)
	s.handleOwner("POST /api/v1/system/worker/sweep", s.handleWorkerSweep)
	s.handleOwner("GET /api/v1/system/schedules", s.handleListSchedules)
	s.handleOwner("PATCH /api/v1/system/schedules/{id}", s.handleUpdateSchedule)
	s.handleOwner("POST /api/v1/system/schedules/{id}/run", s.handleRunScheduleNow)
	s.handleOwner("GET /api/v1/system/schedules/history", s.handleScheduleHistory)
	s.handleOwner("GET /api/v1/system/time", s.handleSystemTime)
	s.handleOwner("GET /api/v1/activity/history", s.handleActivityHistory)
	s.handleOwner("GET /api/v1/activity/history/types", s.handleActivityHistoryTypes)
	s.handleOwner("GET /api/v1/activity/history/export", s.handleActivityHistoryExport)
	s.handleOwner("GET /api/v1/activity/history/{id}", s.handleActivityHistoryGet)
	s.handleOwner("DELETE /api/v1/activity/history", s.handleActivityHistoryPrune)
	s.handleOwner("GET /api/v1/system/logs", s.handleSystemLogs)
	s.handleOwner("GET /api/v1/system/logs/stream", s.handleSystemLogsStream)
	s.handleOwner("GET /api/v1/system/logs/config", s.handleGetLogConfig)
	s.handleOwner("PATCH /api/v1/system/logs/config", s.handleSaveLogConfig)
	s.handleOwner("POST /api/v1/system/logs/clear", s.handleClearLogs)
	s.handleOwner("POST /api/v1/system/logs/test-sink", s.handleTestLogSink)
	s.handleOwner("GET /api/v1/system/hosting", s.handleGetHosting)
	s.handleOwner("PATCH /api/v1/system/hosting", s.handlePatchHosting)
	s.handleOwner("POST /api/v1/system/hosting/snippet", s.handleHostingSnippet)
	s.registerCloudflareRoutes()
	s.handleOwner("GET /api/v1/cleanup/rules", s.handleListCleanupRules)
	s.handleOwner("POST /api/v1/cleanup/rules", s.handleCreateCleanupRule)
	s.handleOwner("PATCH /api/v1/cleanup/rules/{id}", s.handleUpdateCleanupRule)
	s.handleOwner("DELETE /api/v1/cleanup/rules/{id}", s.handleDeleteCleanupRule)
	s.handleOwner("POST /api/v1/cleanup/rules/{id}/preview", s.handlePreviewCleanupRule)
	s.handleOwner("POST /api/v1/cleanup/rules/{id}/apply", s.handleApplyCleanupRule)
	s.handleOwner("GET /api/v1/cleanup/runs", s.handleListCleanupRuns)
	s.handleOwner("GET /api/v1/cleanup/runs/{id}/items", s.handleListCleanupRunItems)
	s.handleOwner("GET /api/v1/cleanup/trash", s.handleListCleanupTrash)
	s.handleOwner("POST /api/v1/cleanup/trash/{id}/restore", s.handleRestoreCleanupTrash)
	s.handleOwner("DELETE /api/v1/cleanup/trash/{id}", s.handlePurgeCleanupTrash)
	s.handleOwner("POST /api/v1/cleanup/trash/purge-expired", s.handlePurgeExpiredCleanupTrash)
	s.handleOwner("GET /api/v1/cleanup/storage-history", s.handleGetStorageHistory)
	s.handleAuth("GET /api/v1/cleanup/leaving-soon", s.handleListLeavingSoon)
	s.handleAuth("POST /api/v1/cleanup/leaving-soon/{id}/keep", s.handleKeepLeavingSoon)
	s.handleOwner("PUT /api/v1/titles/{id}/pin", s.handleSetTitlePinned)
	s.handleOwner("PATCH /api/v1/titles/{id}/monitored", s.handleSetTitleMonitored)
	s.handleAuth("GET /api/v1/player/library", s.handlePlayerLibrary)
	s.handleAuth("GET /api/v1/player/title-showcase", s.handlePlayerTitleShowcase)
	s.handleAuth("GET /api/v1/player/theme-audio", s.handlePlayerThemeAudio)
	s.handleAuth("GET /api/v1/player/stream", s.handlePlayerStream)
	s.handleAuth("GET /api/v1/player/download", s.handlePlayerDownload)
	s.handleAuth("GET /api/v1/player/subtitle", s.handlePlayerSubtitle)
	s.handleAuth("GET /api/v1/player/tracks", s.handlePlayerTracks)
	s.handleAuth("GET /api/v1/player/markers", s.handlePlayerMarkers)
	s.handleAuth("GET /api/v1/player/embedded-subtitle", s.handlePlayerEmbeddedSubtitle)
	s.handleAuth("POST /api/v1/player/cast-token", s.handleCreateCastToken)
	s.handleToken("GET /api/v1/player/cast/stream", s.handleCastStream)
	s.handleToken("HEAD /api/v1/player/cast/stream", s.handleCastStream)
	s.handleToken("OPTIONS /api/v1/player/cast/stream", s.handleCastStream)
	s.handleToken("GET /api/v1/player/cast/subtitle", s.handleCastSubtitle)
	s.handleToken("HEAD /api/v1/player/cast/subtitle", s.handleCastSubtitle)
	s.handleToken("OPTIONS /api/v1/player/cast/subtitle", s.handleCastSubtitle)
	s.handleAuth("GET /api/v1/player/continue-watching", s.handleContinueWatching)
	s.handleAuth("GET /api/v1/player/progress", s.handleGetProgress)
	s.handleOwner("GET /api/v1/player/transcode/settings", s.handleGetLiveTranscodeSettings)
	s.handleOwner("PUT /api/v1/player/transcode/settings", s.handlePutLiveTranscodeSettings)
	s.handleAuth("POST /api/v1/player/play-info", s.handlePlayInfo)
	s.handleAuth("POST /api/v1/player/hls/start", s.handleHLSStart)
	s.handleAuth("GET /api/v1/player/hls/{id}/index.m3u8", s.handleHLSPlaylist)
	s.handleAuth("GET /api/v1/player/hls/{id}/{segment}", s.handleHLSSegment)
	s.handleAuth("DELETE /api/v1/player/hls/{id}", s.handleHLSStop)
	s.handleAuth("GET /api/v1/player/transcode", s.handleLiveTranscodeStream)
	s.handleAuth("PUT /api/v1/player/progress", s.handlePutProgress)
	s.handleAuth("DELETE /api/v1/player/progress", s.handleDeleteProgress)
	s.handleAuth("GET /api/v1/player/speed-test", s.handlePlayerSpeedTest)
	s.handleAuth("GET /api/v1/player/show-prefs", s.handleGetShowPrefs)
	s.handleAuth("PUT /api/v1/player/show-prefs", s.handlePutShowPrefs)
	s.handleAuth("GET /api/v1/player/shuffle-tv", s.handleGetShuffleTV)
	s.handleAuth("GET /api/v1/player/pick-tonight", s.handlePickTonight)
	s.handleAuth("GET /api/v1/photos/library", s.handlePhotosLibrary)
	s.handleAuth("GET /api/v1/photos/random", s.handlePhotosRandom)
	s.handleAuth("GET /api/v1/photos/file", s.handlePhotosFile)
	s.handleAuth("POST /api/v1/watch-party/rooms", s.handleCreateWatchPartyRoom)
	s.handleAuth("GET /api/v1/watch-party/rooms/{code}", s.handleGetWatchPartyRoom)
	s.handleAuth("POST /api/v1/watch-party/rooms/{code}/join", s.handleJoinWatchPartyRoom)
	s.handleAuth("POST /api/v1/watch-party/rooms/{code}/state", s.handleUpdateWatchPartyState)
	s.handleAuth("POST /api/v1/watch-party/rooms/{code}/react", s.handleReactWatchPartyRoom)
	s.handleAuth("POST /api/v1/watch-party/rooms/{code}/leave", s.handleLeaveWatchPartyRoom)
	s.registerOnDemandRoutes()
	s.registerIPTVRoutes()
	s.registerExchangeRoutes()
	s.registerConnectRoutes()
	s.registerRoutingRoutes()
	s.handleOwner("POST /api/v1/scanner/scan", s.handleScannerScan)
	s.handleOwner("POST /api/v1/scanner/import", s.handleScannerImport)
	s.handleOwner("POST /api/v1/library/scan", s.handleLibraryRefresh)
	s.handleOwner("GET /api/v1/library/scan/status", s.handleLibraryRefreshStatus)
	s.handleOwner("GET /api/v1/system/doctor", s.handleSystemDoctor)
	s.handleOwner("POST /api/v1/system/doctor/checkpoint", s.handleDoctorCheckpoint)
	s.handleOwner("POST /api/v1/system/path/validate", s.handleValidatePath)
	s.handleOwner("GET /api/v1/system/path/suggestions", s.handleFolderSuggestions)
	s.handleOwner("GET /api/v1/system/fs/browse", s.handleBrowseFS)
	s.handleOwner("POST /api/v1/system/fs/mkdir", s.handleMkdirFS)
	s.handleOwner("GET /api/v1/system/network-ledger", s.handleNetworkLedger)
	s.handleAuth("GET /api/v1/decision/profiles", s.handleDecisionProfiles)
	s.handleOwner("POST /api/v1/decision/profiles", s.handleCreateProfile)
	s.handleOwner("PATCH /api/v1/decision/profiles/{id}", s.handleUpdateProfile)
	s.handleOwner("DELETE /api/v1/decision/profiles/{id}", s.handleDeleteProfile)
	s.handleAuth("POST /api/v1/decision/evaluate", s.handleDecisionEvaluate)
	s.handleAuth("GET /api/v1/settings/metadata", s.handleGetMetadataSettings)
	s.handleOwner("POST /api/v1/settings/metadata", s.handleSaveMetadataSettings)
	s.handleAuth("GET /api/v1/discover/smart-hunt", s.handleDiscoverSmartHunt)
	s.handleAuth("GET /api/v1/discover/smart-hunt/settings", s.handleGetSmartHuntSettings)
	s.handleAuth("PUT /api/v1/discover/smart-hunt/settings", s.handlePutSmartHuntSettings)
	s.handleAuth("GET /api/v1/discover/trending", s.handleDiscoverTrending)
	s.handleAuth("GET /api/v1/discover/movies", s.handleDiscoverMovies)
	s.handleAuth("GET /api/v1/discover/tv", s.handleDiscoverTV)
	s.handleAuth("GET /api/v1/discover/search", s.handleDiscoverSearch)
	s.handleAuth("GET /api/v1/discover/tv/{tmdbId}/seasons", s.handleDiscoverTVSeasons)
	s.handleAuth("GET /api/v1/discover/tv/{tmdbId}/season/{num}", s.handleDiscoverTVSeasonEpisodes)
	s.handleAuth("GET /api/v1/discover/credits/{mediaType}/{tmdbId}", s.handleDiscoverCredits)
	s.handleAuth("GET /api/v1/discover/showcase/{mediaType}/{tmdbId}", s.handleDiscoverShowcase)
	s.handleAuth("GET /api/v1/discover/theme-audio/{mediaType}/{tmdbId}", s.handleDiscoverThemeAudio)
	s.handleAuth("GET /api/v1/discover/person/{personId}", s.handleGetPersonFilmography)
	s.handleAuth("GET /api/v1/discover/recommendations", s.handleDiscoverRecommendations)
	s.handleAuth("GET /api/v1/watchlist", s.handleListWatchlist)
	s.handleAuth("POST /api/v1/watchlist", s.handleAddWatchlist)
	s.handleAuth("DELETE /api/v1/watchlist/{mediaType}/{tmdbId}", s.handleRemoveWatchlist)
	s.handleAuth("GET /api/v1/blacklist", s.handleListBlacklist)
	s.handleAuth("POST /api/v1/blacklist", s.handleAddBlacklist)
	s.handleAuth("DELETE /api/v1/blacklist/{id}", s.handleDeleteBlacklist)
	s.handleOwner("GET /api/v1/apps", s.handleListApps)
	s.handleOwner("POST /api/v1/apps", s.handleCreateApp)
	s.handleOwner("GET /api/v1/apps/queue", s.handleAppsQueue)
	s.handleOwner("POST /api/v1/apps/{id}/test", s.handleTestApp)
	s.handleOwner("POST /api/v1/apps/{id}/import", s.handleImportApp)
	s.handleOwner("DELETE /api/v1/apps/{id}", s.handleDeleteApp)
	s.handleAuth("GET /api/v1/blocklist", s.handleListBlocklist)
	s.handleOwner("POST /api/v1/blocklist", s.handleAddBlocklist)
	s.handleOwner("DELETE /api/v1/blocklist/{id}", s.handleDeleteBlocklist)
	s.handleAuth("GET /api/v1/movies/search", s.handleSearchMovies)
	s.handleAuth("GET /api/v1/movies", s.handleListMovies)
	s.handleAuth("GET /api/v1/movies/{id}", s.handleGetMovie)
	s.handleOwner("POST /api/v1/movies", s.handleAddMovie)
	s.handleOwner("POST /api/v1/movies/{id}/slots", s.handleAddMovieSlot)
	s.handleOwner("PATCH /api/v1/movies/{id}/slots/{slotId}", s.handlePatchMovieSlot)
	s.handleOwner("DELETE /api/v1/movies/{id}/slots/{slotId}", s.handleDeleteMovieSlot)
	s.handleOwner("POST /api/v1/movies/{id}/search", s.handleMovieReleaseSearch)
	s.handleOwner("POST /api/v1/movies/{id}/grab", s.handleMovieReleaseGrab)
	s.handleOwner("POST /api/v1/movies/{id}/sync", s.handleSyncMovie)
	s.handleOwner("DELETE /api/v1/movies/{id}", s.handleDeleteMovie)
	s.handleAuth("GET /api/v1/tv", s.handleListTV)
	s.handleAuth("GET /api/v1/tv/{id}", s.handleGetTV)
	s.handleOwner("POST /api/v1/tv", s.handleAddTV)
	s.handleOwner("POST /api/v1/tv/sync-unsynced", s.handleSyncUnsyncedTV)
	s.handleOwner("POST /api/v1/tv/{id}/sync", s.handleSyncTV)
	s.handleOwner("PATCH /api/v1/tv/{id}/profile", s.handlePatchTVProfile)
	s.handleOwner("POST /api/v1/tv/{id}/seasons/{season}/search", s.handleSeasonReleaseSearch)
	s.handleOwner("POST /api/v1/tv/{id}/seasons/{season}/grab", s.handleSeasonReleaseGrab)
	s.handleOwner("POST /api/v1/tv/{id}/episodes/{epId}/search", s.handleEpisodeReleaseSearch)
	s.handleOwner("POST /api/v1/tv/{id}/episodes/{epId}/grab", s.handleEpisodeReleaseGrab)
	s.handleOwner("PATCH /api/v1/tv/{id}/episodes/{epId}", s.handlePatchEpisode)
	s.handleOwner("DELETE /api/v1/tv/{id}", s.handleDeleteTV)
	s.handleAuth("GET /api/v1/calendar", s.handleCalendar)
	s.handleAuth("GET /api/v1/calendar.ics", s.handleCalendarICS)
	s.handleAuth("GET /api/v1/sports-events", s.handleListSportsEvents)
	s.handleAuth("GET /api/v1/sports-events/{id}", s.handleGetSportsEvent)
	s.handleOwner("POST /api/v1/sports-events", s.handleCreateSportsEvent)
	s.handleOwner("PATCH /api/v1/sports-events/{id}", s.handleUpdateSportsEvent)
	s.handleOwner("DELETE /api/v1/sports-events/{id}", s.handleDeleteSportsEvent)
	s.handleOwner("POST /api/v1/sports-events/{id}/search", s.handleSearchSportsEvent)
	s.handleOwner("POST /api/v1/sports-events/{id}/grab", s.handleGrabSportsEvent)
	s.handleOwner("GET /api/v1/channels/ytdlp", s.handleChannelsYTDLP)
	s.handleAuth("GET /api/v1/channels", s.handleListChannels)
	s.handleAuth("GET /api/v1/channels/{id}", s.handleGetChannel)
	s.handleAuth("GET /api/v1/channels/{id}/items", s.handleListChannelItems)
	s.handleOwner("POST /api/v1/channels", s.handleCreateChannel)
	s.handleOwner("PATCH /api/v1/channels/{id}", s.handleUpdateChannel)
	s.handleOwner("DELETE /api/v1/channels/{id}", s.handleDeleteChannel)
	s.handleOwner("POST /api/v1/channels/{id}/sync", s.handleSyncChannel)
	s.handleOwner("POST /api/v1/channels/{id}/archive", s.handleArchiveChannel)
	s.handleOwner("GET /api/v1/download-clients", s.handleListDownloadClients)
	s.handleOwner("GET /api/v1/download-clients/categories", s.handleListDownloadClientCategories)
	s.handleOwner("POST /api/v1/download-clients", s.handleAddDownloadClient)
	s.handleOwner("POST /api/v1/download-clients/test", s.handleTestDownloadClientDraft)
	s.handleOwner("PATCH /api/v1/download-clients/{id}", s.handlePatchDownloadClient)
	s.handleOwner("POST /api/v1/download-clients/{id}/test", s.handleTestDownloadClient)
	s.handleOwner("DELETE /api/v1/download-clients/{id}", s.handleDeleteDownloadClient)
	s.handleAuth("GET /api/v1/downloads", s.handleListDownloads)
	s.handleOwner("GET /api/v1/downloads/live", s.handleLiveDownloads)
	s.handleOwner("POST /api/v1/downloads/live/control", s.handleControlLiveDownload)
	s.handleOwner("POST /api/v1/downloads/live/bulk", s.handleBulkLiveDownloads)
	s.handleOwner("POST /api/v1/downloads/live/speed-limit", s.handleSpeedLimitLiveDownloads)
	s.handleOwner("GET /api/v1/downloads/staging-health", s.handleStagingHealth)
	s.handleOwner("POST /api/v1/downloads/staging-cleanup", s.handleStagingCleanup)
	s.handleOwner("GET /api/v1/downloads/path-diagnostics", s.handleDownloadPathDiagnostics)
	s.handleOwner("GET /api/v1/downloads/providers/stats", s.handleUsenetProviderStats)
	s.handleOwner("GET /api/v1/downloads/torrent/settings", s.handleNativeTorrentSettings)
	s.handleOwner("PUT /api/v1/downloads/torrent/settings", s.handleSaveNativeTorrentSettings)
	s.handleOwner("POST /api/v1/downloads/torrent/add", s.handleAddNativeTorrent)
	s.handleOwner("POST /api/v1/downloads/torrent/{hash}/pause", s.handleNativeTorrentAction("pause"))
	s.handleOwner("POST /api/v1/downloads/torrent/{hash}/resume", s.handleNativeTorrentAction("resume"))
	s.handleOwner("POST /api/v1/downloads/torrent/{hash}/recheck", s.handleNativeTorrentAction("recheck"))
	s.handleOwner("DELETE /api/v1/downloads/torrent/{hash}", s.handleRemoveNativeTorrent)
	s.handleOwner("POST /api/v1/downloads", s.handleCreateDownload)
	s.handleOwner("POST /api/v1/downloads/{id}/transition", s.handleTransitionDownload)
	s.handleOwner("POST /api/v1/downloads/{id}/import", s.handleImportDownload)
	s.handleOwner("POST /api/v1/downloads/{id}/search-again", s.handleSearchAgainForDownload)
	s.handleOwner("POST /api/v1/downloads/import-sweep", s.handleImportSweep)
	s.handleOwner("GET /api/v1/swaparr/config", s.handleGetSwaparrConfig)
	s.handleOwner("PATCH /api/v1/swaparr/config", s.handleSaveSwaparrConfig)
	s.handleOwner("GET /api/v1/swaparr/strikes", s.handleListSwaparrStrikes)
	s.handleOwner("POST /api/v1/swaparr/sweep", s.handleSwaparrSweep)
	s.handleOwner("GET /api/v1/queue-guard/config", s.handleGetQueueGuardConfig)
	s.handleOwner("PATCH /api/v1/queue-guard/config", s.handleSaveSwaparrConfig)
	s.handleOwner("GET /api/v1/queue-guard/strikes", s.handleListSwaparrStrikes)
	s.handleOwner("DELETE /api/v1/queue-guard/strikes/{id}", s.handleDeleteQueueGuardStrike)
	s.handleOwner("POST /api/v1/queue-guard/sweep", s.handleSwaparrSweep)
	s.handleOwner("POST /api/v1/queue-guard/malware/check", s.handleQueueGuardMalwareCheck)
	s.handleOwner("GET /api/v1/indexers/presets", s.handleIndexerPresets)
	s.handleOwner("POST /api/v1/indexers/test", s.handleTestIndexerFeed)
	s.handleOwner("GET /api/v1/indexers", s.handleListIndexers)
	s.handleOwner("POST /api/v1/indexers", s.handleAddIndexer)
	s.handleOwner("PATCH /api/v1/indexers/{id}", s.handlePatchIndexer)
	s.handleOwner("POST /api/v1/indexers/{id}/test", s.handleTestIndexer)
	s.handleOwner("DELETE /api/v1/indexers/{id}", s.handleDeleteIndexer)
	s.handleOwner("POST /api/v1/indexers/search", s.handleSearchIndexers)
	s.handleAuth("GET /api/v1/requests", s.handleListRequests)
	s.handleAuth("GET /api/v1/requests/progress", s.handleRequestsProgress)
	s.handleAuth("POST /api/v1/requests", s.handleCreateRequest)
	s.handleAuth("GET /api/v1/requests/options", s.handleGetRequestOptions)
	s.handleAuth("GET /api/v1/requests/scopes", s.handleGetRequestScopes)
	s.handleOwner("PATCH /api/v1/requests/options", s.handlePatchRequestOptions)
	s.handleOwner("POST /api/v1/requests/{id}/approve", s.handleApproveRequest)
	s.handleOwner("POST /api/v1/requests/{id}/deny", s.handleDenyRequest)
	s.handleOwner("POST /api/v1/requests/bulk", s.handleBulkRequests)
	s.handleAuth("POST /api/v1/requests/{id}/vote", s.handleVoteRequest)
	s.handleAuth("GET /api/v1/requests/ready", s.handleRequestsReady)
	s.handleAuth("POST /api/v1/requests/{id}/ready/dismiss", s.handleDismissRequestReady)
	s.handleAuth("GET /api/v1/watch-stats/overview", s.handleWatchStatsOverview)
	s.handleOwner("PATCH /api/v1/watch-stats/settings", s.handlePatchWatchStatsSettings)
	s.handleOwner("DELETE /api/v1/watch-stats/history", s.handleClearWatchHistory)
	s.handleOwner("POST /api/v1/watch-stats/streams/{id}/stop", s.handleStopWatchStream)
	s.handleAuth("GET /api/v1/issues", s.handleListIssues)
	s.handleAuth("POST /api/v1/issues", s.handleCreateIssue)
	s.handleOwner("POST /api/v1/issues/scan", s.handleScanMediaHealth)
	s.handleOwner("POST /api/v1/issues/{id}/verify", s.handleVerifyMediaIssue)
	s.handleOwner("POST /api/v1/issues/{id}/replace", s.handleReplaceMediaIssue)
	s.handleOwner("PATCH /api/v1/issues/{id}", s.handleUpdateIssue)
	s.handleOwner("DELETE /api/v1/issues/{id}", s.handleDeleteIssue)
	s.handleOwner("POST /api/v1/bridge/test", s.handleBridgeTest)
	s.handleOwner("POST /api/v1/bridge/migrate", s.handleBridgeMigrate)
	s.handleOwner("POST /api/v1/bridge/undo", s.handleBridgeUndo)
	s.handleOwner("GET /api/v1/media/library-browse", s.handleMediaLibraryBrowse)
	s.handleOwner("GET /api/v1/library/roots", s.handleListLibraryRoots)
	s.handleOwner("POST /api/v1/library/roots", s.handleAddLibraryRoot)
	s.handleOwner("POST /api/v1/library/roots/validate", s.handleValidateLibraryRoot)
	s.handleOwner("PUT /api/v1/library/roots/default", s.handleSetDefaultLibraryRoot)
	s.handleOwner("PATCH /api/v1/library/roots/{id}", s.handleUpdateLibraryRoot)
	s.handleOwner("GET /api/v1/library/roots/{id}/usage", s.handleLibraryRootUsage)
	s.handleOwner("DELETE /api/v1/library/roots/{id}", s.handleDeleteLibraryRoot)
	s.handleOwner("GET /api/v1/titles/{id}/location", s.handleGetTitleLocation)
	s.handleOwner("PUT /api/v1/titles/{id}/location", s.handlePutTitleLocation)
	s.handleOwner("POST /api/v1/media/probe", s.handleMediaProbe)
	s.handleOwner("POST /api/v1/media/inspect", s.handleMediaInspect)
	s.handleOwner("GET /api/v1/media/optimizer/info", s.handleOptimizerInfo)
	s.handleOwner("GET /api/v1/media/presets", s.handleListConvertPresets)
	s.handleOwner("POST /api/v1/media/presets", s.handleCreateConvertPreset)
	s.handleOwner("PATCH /api/v1/media/presets/{id}", s.handleUpdateConvertPreset)
	s.handleOwner("DELETE /api/v1/media/presets/{id}", s.handleDeleteConvertPreset)
	s.handleOwner("GET /api/v1/media/gpus", s.handleListGPUs)
	s.handleOwner("PATCH /api/v1/media/gpus", s.handleSaveGPUs)
	s.handleOwner("GET /api/v1/media/convert-rules", s.handleGetConvertRules)
	s.handleOwner("PATCH /api/v1/media/convert-rules", s.handleSaveConvertRules)
	s.handleOwner("POST /api/v1/media/convert-rules/preview", s.handlePreviewConvertRules)
	s.handleOwner("GET /api/v1/media/flows", s.handleGetConvertFlows)
	s.handleOwner("PUT /api/v1/media/flows", s.handlePutConvertFlows)
	s.handleOwner("POST /api/v1/media/flows/evaluate", s.handleEvaluateConvertFlow)
	s.handleOwner("POST /api/v1/media/markers/detect", s.handleDetectMarkers)
	s.handleOwner("POST /api/v1/media/optimizer/enqueue", s.handleTranscodeCreate)
	s.handleOwner("POST /api/v1/media/transcodes/dry-run", s.handleTranscodeDryRun)
	s.handleOwner("POST /api/v1/media/transcodes", s.handleTranscodeCreate)
	s.handleOwner("GET /api/v1/media/transcodes", s.handleTranscodeList)
	s.handleOwner("GET /api/v1/media/transcodes/{id}", s.handleTranscodeGet)
	s.handleOwner("POST /api/v1/media/transcodes/{id}/cancel", s.handleTranscodeCancel)
	s.handleOwner("GET /api/v1/webhooks/event-types", s.handleWebhookEventTypes)
	s.handleOwner("GET /api/v1/webhooks", s.handleListWebhooks)
	s.handleOwner("POST /api/v1/webhooks", s.handleAddWebhook)
	s.handleOwner("POST /api/v1/webhooks/test", s.handleTestWebhookDraft)
	s.handleOwner("PATCH /api/v1/webhooks/{id}", s.handlePatchWebhook)
	s.handleOwner("POST /api/v1/webhooks/{id}/test", s.handleTestWebhook)
	s.handleOwner("DELETE /api/v1/webhooks/{id}", s.handleDeleteWebhook)
	s.handleOwner("GET /api/v1/email/presets", s.handleEmailPresets)
	s.handleOwner("GET /api/v1/email/config", s.handleGetEmailConfig)
	s.handleOwner("PATCH /api/v1/email/config", s.handlePatchEmailConfig)
	s.handleOwner("POST /api/v1/email/test", s.handleTestEmail)
	s.handleOwner("GET /api/v1/drives/capabilities", s.handleDrivesCapabilities)
	s.handleOwner("GET /api/v1/drives/overview", s.handleDrivesOverview)
	s.handleOwner("GET /api/v1/system/pulse", s.handleSystemPulse)
	s.handleOwner("GET /api/v1/desktop/browser", s.handleGetDesktopBrowser)
	s.handleOwner("PUT /api/v1/desktop/browser", s.handlePutDesktopBrowser)
	s.handleOwner("POST /api/v1/desktop/browser/install", s.handleInstallDesktopBrowser)
	s.handleOwner("POST /api/v1/desktop/browser/uninstall", s.handleUninstallDesktopBrowser)
	s.handleOwner("POST /api/v1/desktop/browser/stop", s.handleStopDesktopBrowser)
	s.handleOwner("GET /api/v1/desktop/browser/session/ws", s.handleDesktopBrowserWS)
	s.handleOwner("POST /api/v1/desktop/browser/clear-history", s.handleClearDesktopBrowserHistory)
	s.handleAuth("GET /api/v1/vpn/presets", s.handleVPNPresets)
	s.handleAuth("GET /api/v1/vpn/status", s.handleVPNPublicStatus)
	s.handleOwner("GET /api/v1/vpn/config", s.handleGetVPNConfig)
	s.handleOwner("PATCH /api/v1/vpn/config", s.handlePatchVPNConfig)
	s.handleOwner("POST /api/v1/vpn/gluetun/probe", s.handleProbeGluetun)
	s.handleOwner("POST /api/v1/vpn/sync-port", s.handleSyncVPNPort)
	s.handleOwner("POST /api/v1/vpn/compose", s.handleVPNCompose)
	s.handleOwner("POST /api/v1/vpn/wireguard/validate", s.handleValidateWireGuard)
	s.handleOwner("POST /api/v1/vpn/wireguard/sample", s.handleSampleWireGuard)
	s.handleAuth("POST /api/v1/mcp", s.mcp.ServeHTTP)

	// ── Update Checker, Import Lists, Catalog/Duplicates, Ops, External Player, Playlists & PWA ──
	s.RegisterUpdateAndImportListRoutes()
	s.registerCatalogDuplicatesRoutes()
	s.RegisterOpsRoutes()
	s.RegisterExternalPlayerRoutes()
	s.registerPlaylistsSubtitlesTrailersRoutes()
	s.handleOwner("GET /api/v1/system/launch-readiness", s.handleLaunchReadiness)
	s.registerRemoteAccessRoutes()
	manifestHandler := web.ServeManifestDynamic(func() string {
		if s.hosting == nil {
			return ""
		}
		return s.hosting.getConfig().BaseURL
	})
	s.handlePublic("GET /manifest.webmanifest", manifestHandler)
	s.handlePublic("HEAD /manifest.webmanifest", manifestHandler)

	// ── Unknown API paths and wrong methods ───────────────────────────────
	s.mux.HandleFunc(unknownAPIPattern, s.handleUnknownAPI)

	// ── Embedded Svelte 5 SPA ─────────────────────────────────────────────
	s.mux.Handle("/", web.SPAHandlerWithBase(func() string {
		if s.hosting == nil {
			return ""
		}
		return s.hosting.getConfig().BaseURL
	}))
}

// unknownAPIPattern catches every /api/ request no registered route matches, so it gets a JSON
// error instead of falling through to the app shell.
const unknownAPIPattern = "/api/"

// handleUnknownAPI answers 405 with an Allow header when the path exists under another method,
// and 404 otherwise.
func (s *Server) handleUnknownAPI(w http.ResponseWriter, r *http.Request) {
	var allow []string
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		probe := r.Clone(r.Context())
		probe.Method = method
		if _, pattern := s.mux.Handler(probe); pattern != "" && pattern != unknownAPIPattern {
			allow = append(allow, method)
		}
	}
	if len(allow) > 0 {
		w.Header().Set("Allow", strings.Join(allow, ", "))
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeError(w, http.StatusNotFound, "not found")
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"app":     "Vibarr",
		"version": config.Version,
	})
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"version": config.Version})
}

func (s *Server) filterBlacklisted(r *http.Request, items []metadata.MovieSearchHit) []metadata.MovieSearchHit {
	user, ok := auth.UserFromContext(r.Context())
	uname := ""
	if ok && user != nil && user.ID > 0 {
		uname = user.Username
	}
	// Fail-closed Allowlist-First Kids Profile enforcement (always server-side!)
	var kidAllowed map[string]bool
	if ok && user.Role == "kid" {
		kidAllowed = s.auth.AllowedKeysForKid(r.Context(), user.ID)
		if len(kidAllowed) == 0 {
			return []metadata.MovieSearchHit{}
		}
	}
	hidden := s.blacklist.HiddenKeys(r.Context(), uname)
	openReq := s.openRequestStatusByKey(r.Context())
	out := make([]metadata.MovieSearchHit, 0, len(items))
	for _, it := range items {
		key := fmt.Sprintf("%s:%d", it.MediaType, it.TMDBID)
		if hidden[key] {
			continue
		}
		if kidAllowed != nil && !kidAllowed[key] {
			continue
		}
		it.TitleID = 0
		it.Playable = false
		if st := openReq[key]; st != "" {
			it.RequestStatus = st
		}
		out = append(out, it)
	}
	s.decorateHitsWithLibraryStatus(r.Context(), user, out)
	return out
}

// openRequestStatusByKey maps "movie:<tmdb_id>" / "tv:<tmdb_id>" to "pending" or "approved"
// so discovery views can mark already-requested titles without exposing who requested them.
func (s *Server) openRequestStatusByKey(ctx context.Context) map[string]string {
	out := map[string]string{}
	rows, err := s.db.Main.QueryContext(ctx,
		"SELECT media_type, tmdb_id, status FROM requests WHERE tmdb_id > 0 AND status IN ('pending', 'approved')")
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var mt, st string
		var tid int64
		if rows.Scan(&mt, &tid, &st) == nil && tid > 0 {
			k := fmt.Sprintf("%s:%d", mt, tid)
			if out[k] != "approved" {
				out[k] = st
			}
		}
	}
	return out
}

type watchSeed struct {
	MediaType string
	TMDBID    int64
	Title     string
}

func (s *Server) watchSeedsForUser(ctx context.Context, userID int64, limit int) []watchSeed {
	if userID <= 0 || limit <= 0 {
		return nil
	}
	rows, err := s.db.Main.QueryContext(ctx,
		"SELECT wp.media_type, wp.tmdb_id, COALESCE(t.title, '') "+
			"FROM watch_progress wp LEFT JOIN titles t ON t.id = wp.title_id "+
			"WHERE wp.user_id = ? AND wp.tmdb_id > 0 AND wp.media_type IN ('movie','tv') "+
			"AND (wp.completed = 1 OR (wp.duration_s > 0 AND wp.position_s / wp.duration_s >= 0.10)) "+
			"ORDER BY wp.updated_at DESC LIMIT 12",
		userID,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()
	seen := map[string]bool{}
	var seeds []watchSeed
	for rows.Next() {
		var sd watchSeed
		if rows.Scan(&sd.MediaType, &sd.TMDBID, &sd.Title) == nil {
			k := fmt.Sprintf("%s:%d", sd.MediaType, sd.TMDBID)
			if seen[k] {
				continue
			}
			seen[k] = true
			seeds = append(seeds, sd)
			if len(seeds) >= limit {
				break
			}
		}
	}
	return seeds
}

func (s *Server) ownedTMDBKeys(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT lower(trim(media_type)), tmdb_id FROM titles WHERE tmdb_id IS NOT NULL AND tmdb_id > 0")
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var mt string
		var tid int64
		if rows.Scan(&mt, &tid) == nil {
			out[fmt.Sprintf("%s:%d", mt, tid)] = true
		}
	}
	return out
}

// kidHasEmptyAllowlist reports whether the caller is a kid account with no allowlisted titles,
// letting discovery/search routes return an empty list without making an upstream metadata request.
func (s *Server) kidHasEmptyAllowlist(r *http.Request) bool {
	user, ok := auth.UserFromContext(r.Context())
	return ok && user != nil && user.Role == "kid" && len(s.auth.AllowedKeysForKid(r.Context(), user.ID)) == 0
}

func (s *Server) filterOwnedTMDB(ctx context.Context, items []metadata.MovieSearchHit) []metadata.MovieSearchHit {
	if len(items) == 0 {
		return items
	}
	owned := s.ownedTMDBKeys(ctx)
	if len(owned) == 0 {
		return items
	}
	out := make([]metadata.MovieSearchHit, 0, len(items))
	for _, h := range items {
		k := fmt.Sprintf("%s:%d", h.MediaType, h.TMDBID)
		if !owned[k] {
			out = append(out, h)
		}
	}
	return out
}

func parseDiscoverFilter(r *http.Request) (metadata.DiscoverFilter, bool) {
	q := r.URL.Query()
	f := metadata.DiscoverFilter{
		Page:  parseDiscoverPage(r),
		Sort:  strings.TrimSpace(q.Get("sort")),
		Genre: strings.TrimSpace(q.Get("genre")),
		Era:   strings.TrimSpace(q.Get("era")),
	}
	if rawR := strings.TrimSpace(q.Get("min_rating")); rawR != "" {
		if v, err := strconv.ParseFloat(rawR, 64); err == nil && v >= 0 && v <= 9 {
			f.MinRating = v
		}
	}
	hideOwned := q.Get("hide_owned") == "1" || strings.EqualFold(q.Get("hide_owned"), "true")
	return f, hideOwned
}

func parseDiscoverPage(r *http.Request) int {
	raw := strings.TrimSpace(r.URL.Query().Get("page"))
	if raw == "" {
		return 1
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 1
	}
	return metadata.ClampDiscoverPage(n)
}

// setupWorkspaceProfile is the optional Workspace Profile a client may send with initial setup.
// Omitted fields keep their defaults (Usenet Only, Standalone, every optional tool visible).
type setupWorkspaceProfile struct {
	DownloadMode         *string `json:"download_mode"`
	StackMode            *string `json:"stack_mode"`
	DownloaderMode       *string `json:"downloader_mode"`
	ModuleRequests       *bool   `json:"module_requests"`
	RequestsForMembers   *bool   `json:"requests_for_members"`
	ModuleMediaConvert   *bool   `json:"module_media_convert"`
	ModuleSportsCreators *bool   `json:"module_sports_creators"`
	ModuleWebPlayer      *bool   `json:"module_web_player"`
	ModuleIPTV           *bool   `json:"module_iptv"`
	ModuleQueueGuard     *bool   `json:"module_queue_guard"`
	ModuleCreators       *bool   `json:"module_creators"`
	ModuleSports         *bool   `json:"module_sports"`
	ModuleCleanup        *bool   `json:"module_cleanup"`
}

// settingsPatch validates the profile and returns the general settings to persist.
func (p *setupWorkspaceProfile) settingsPatch() (map[string]any, error) {
	out := map[string]any{}
	if p == nil {
		return out, nil
	}
	if p.DownloadMode != nil {
		norm, err := downloads.NormalizeDownloadMode(*p.DownloadMode)
		if err != nil {
			return nil, err
		}
		out["download_mode"] = norm
	}
	if p.StackMode != nil {
		norm, err := downloads.NormalizeStackMode(*p.StackMode)
		if err != nil {
			return nil, err
		}
		out["stack_mode"] = norm
	}
	if p.DownloaderMode != nil {
		out["downloader_mode"] = downloads.NormalizeDownloaderMode(*p.DownloaderMode)
	}
	for key, val := range map[string]*bool{
		"module_requests":        p.ModuleRequests,
		"requests_for_members":   p.RequestsForMembers,
		"module_media_convert":   p.ModuleMediaConvert,
		"module_sports_creators": p.ModuleSportsCreators,
		"module_web_player":      p.ModuleWebPlayer,
		"module_iptv":            p.ModuleIPTV,
		"module_queue_guard":     p.ModuleQueueGuard,
		"module_creators":        p.ModuleCreators,
		"module_sports":          p.ModuleSports,
		"module_cleanup":         p.ModuleCleanup,
	} {
		if val != nil {
			out[key] = *val
		}
	}
	return out, nil
}

// writeGeneralSettings upserts key/value pairs into settings(namespace='general').
func (s *Server) writeGeneralSettings(ctx context.Context, patch map[string]any) error {
	if len(patch) == 0 {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		for k, v := range patch {
			raw, _ := json.Marshal(v)
			if _, err := tx.ExecContext(
				ctx,
				"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', ?, ?, ?) "+
					"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at",
				k, string(raw), now,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

func mustUser(w http.ResponseWriter, r *http.Request) (*auth.User, bool) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok || u == nil {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return nil, false
	}
	return u, true
}

// canChangeSecondFactor reports whether the caller may enrol an authenticator or recovery key.
// Only a password session may: an API key, proxy sign-in or the local-network bypass could lock
// the account's owner out of password sign-in without ever knowing the password.
func canChangeSecondFactor(u *auth.User) bool {
	return u.AuthMethod == "session"
}

// confirmSecondFactorChange re-checks the current password (or, with two-factor on, a fresh
// authenticator code) before a second factor is enrolled or rotated.
func (s *Server) confirmSecondFactorChange(w http.ResponseWriter, r *http.Request, user *auth.User, password, totpCode string) bool {
	ipKey := s.passkeyClientIP(r)
	if s.loginRL != nil {
		if allowed, waitSec := s.loginRL.Acquire(ipKey, s.signInLimitName(r, user.Username)); !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(waitSec))
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many verification attempts. Try again in %d seconds.", waitSec))
			return false
		}
	}
	if err := s.auth.ConfirmIdentity(r.Context(), user.ID, password, totpCode); err != nil {
		detail := "Current password is not correct"
		if user.TOTPEnabled {
			detail = "A fresh 6-digit authenticator code is required while two-factor authentication is enabled"
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"detail": detail, "code": "reconfirm_failed"})
		return false
	}
	if s.loginRL != nil {
		s.loginRL.Forgive(ipKey, s.signInLimitName(r, user.Username))
	}
	return true
}

var boolSettingKeys = map[string]bool{
	"auto_import_enabled":        true,
	"player_auto_fullscreen":     true,
	"desktop_locked_off":         true,
	"owner_reset_file_enabled":   true,
	"setup_completed":            true,
	"air_date_guard":             true,
	"auto_backup_enabled":        true,
	"check_for_updates":          true,
	"theme_music_online":         true,
	"show_smart_hunt_home":       true,
	"kids_allowlist_strict":      true,
	"module_requests":            true,
	"requests_for_members":       true,
	"module_media_convert":       true,
	"module_sports_creators":     true,
	"module_web_player":          true,
	"module_iptv":                true,
	"module_queue_guard":         true,
	"module_creators":            true,
	"module_sports":              true,
	"module_cleanup":             true,
	"failed_download_auto_retry": true,
	iptvForMembersKey:            true,
}

// allowedGeneralSettingKeys is the exact allowlist accepted by PATCH /api/v1/settings.
var allowedGeneralSettingKeys = map[string]bool{
	"instance_name":              true,
	"ui_shell_mode":              true,
	"desktop_locked_off":         true,
	"owner_reset_file_enabled":   true,
	"setup_completed":            true,
	"desktop_pinned_apps":        true,
	"desktop_prefs":              true,
	"desktop_notes":              true,
	"hosting_mode":               true,
	"media_scope":                true,
	"delivery_mode":              true,
	"server_announcement":        true,
	"support_link_url":           true,
	"support_link_label":         true,
	"auth_mode":                  true,
	"auto_backup_enabled":        true,
	"check_for_updates":          true,
	"theme_music_online":         true,
	"auto_import_enabled":        true,
	"player_auto_fullscreen":     true,
	"show_smart_hunt_home":       true,
	"timezone":                   true,
	"disk_floor_gb":              true,
	"daily_bandwidth_gb":         true,
	"kids_allowlist_strict":      true,
	"air_date_guard":             true,
	"default_movie_profile":      true,
	"staging_dir":                true,
	"media_dir":                  true,
	"remote_path_maps":           true,
	"download_mode":              true,
	"stack_mode":                 true,
	"downloader_mode":            true,
	"usenet_routing_mode":        true,
	"torrent_routing_mode":       true,
	"module_requests":            true,
	"requests_for_members":       true,
	"module_media_convert":       true,
	"module_sports_creators":     true,
	"module_web_player":          true,
	"module_iptv":                true,
	"module_queue_guard":         true,
	"module_creators":            true,
	"module_sports":              true,
	"module_cleanup":             true,
	"failed_download_auto_retry": true,
	"ytdlp_path":                 true,
	"archive_timeout_min":        true,
	iptvForMembersKey:            true,
	iptvMemberStreamsKey:         true,
}

// workspaceModuleKeys are the Workspace Profile flags every signed-in user may read (they drive the sidebar).
var workspaceModuleKeys = []string{
	"module_requests", "requests_for_members", "module_media_convert", "module_sports_creators", "module_web_player", "module_iptv",
	"module_queue_guard", "module_creators", "module_sports", "module_cleanup",
}

// effectiveMemberRequestsEnabled resolves whether non-admin / household requests are enabled.
// Explicit saved setting wins; if unsaved, existing installs that already have non-owner users
// stay enabled while fresh solo installs default to admin-only (false).
func (s *Server) effectiveMemberRequestsEnabled(ctx context.Context) bool {
	if s == nil || s.db == nil || s.db.Main == nil {
		return false
	}
	if s.getAuthMode() == "no_auth" {
		return false
	}
	var raw string
	if err := s.db.Main.QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'requests_for_members'",
	).Scan(&raw); err == nil {
		var b bool
		if json.Unmarshal([]byte(raw), &b) == nil {
			return b
		}
	}
	var nonOwnerCount int
	if err := s.db.Main.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM users WHERE lower(role) <> 'owner'",
	).Scan(&nonOwnerCount); err == nil && nonOwnerCount > 0 {
		return true
	}
	return false
}

// upgradeWorkspaceProfile fills missing workspace profile fields from older saved values so existing installs keep
// exactly what they had: legacy stack modes map to vibarr/mixed/apps_only, the combined Sports & Creators
// flag seeds the split flags, and Queue Guard is on for any native protocol unless the owner saved an explicit choice.
func upgradeWorkspaceProfile(out map[string]any, saved map[string]bool) {
	if raw, ok := out["stack_mode"].(string); ok {
		if norm, err := downloads.NormalizeStackMode(raw); err == nil {
			out["stack_mode"] = norm
		} else {
			out["stack_mode"] = downloads.StackModeVibarr
		}
	} else {
		out["stack_mode"] = downloads.StackModeVibarr
	}
	if _, ok := out["downloader_mode"]; ok {
		out["downloader_mode"] = downloads.DownloaderModeBuiltin
	}
	legacySC, hasLegacy := out["module_sports_creators"].(bool)
	for _, k := range []string{"module_creators", "module_sports"} {
		if !saved[k] && hasLegacy {
			out[k] = legacySC
		}
	}
	if !saved["module_sports_creators"] {
		c, _ := out["module_creators"].(bool)
		sp, _ := out["module_sports"].(bool)
		out["module_sports_creators"] = c || sp
	}
	// Preserve Live TV (IPTV) for older installs that had the combined module_web_player enabled
	// before Web Player and Live TV (IPTV) were split into independent Media Watch toggles.
	if !saved["module_iptv"] && saved["module_web_player"] {
		if wp, ok := out["module_web_player"].(bool); ok && wp {
			out["module_iptv"] = true
		}
	}
	if !saved["module_queue_guard"] {
		// Queue Guard protects every native protocol (Usenet, torrents, or both); only 3rd-Party Apps Only defaults it off.
		usenetOn, torrentOn := downloads.NativeProtocols(fmt.Sprint(out["download_mode"]), fmt.Sprint(out["stack_mode"]))
		out["module_queue_guard"] = usenetOn || torrentOn
	}
}

func (s *Server) buildSettingsPayload(r *http.Request) map[string]any {
	effMode, modeSource := downloads.EffectiveDownloadMode(r.Context(), s.db)
	effDownloader := downloads.EffectiveDownloaderMode(r.Context(), s.db)
	memberReqEnabled := s.effectiveMemberRequestsEnabled(r.Context())
	defaultHostingMode := "personal"
	if memberReqEnabled {
		defaultHostingMode = "household"
	}
	defaults := map[string]any{
		"instance_name":            "Vibarr",
		"ui_shell_mode":            "classic",
		"desktop_locked_off":       false,
		"owner_reset_file_enabled": false,
		"setup_completed":          false,
		"desktop_pinned_apps":      []any{},
		"desktop_prefs":            map[string]any{},
		"desktop_notes":            "",
		"feature_locks":            s.cfg.Features,
		"hosting_mode":             defaultHostingMode,
		"media_scope":              "both",
		"delivery_mode":            ondemand.DeliveryModeBoth,
		"server_announcement":      "",
		"support_link_url":         "",
		"support_link_label":       "",
		"auth_mode":                "login",
		"auto_backup_enabled":      true,
		"check_for_updates":        true,
		"theme_music_online":       true,
		"auto_import_enabled":      true,
		"player_auto_fullscreen":   true,
		"show_smart_hunt_home":     true,
		"timezone":                 "UTC",
		"disk_floor_gb":            10,
		"daily_bandwidth_gb":       0,
		"kids_allowlist_strict":    true,
		"air_date_guard":           true,
		"default_movie_profile":    "2160p-dv-remux",
		"staging_dir":              config.DefaultStagingDir(),
		"media_dir":                config.DefaultMediaDir(),
		"remote_path_maps":         []importer.PathMap{},
		"ytdlp_path":               "",
		"has_tmdb_api_key":         s.meta.HasTMDBKey(r.Context()),
		"download_mode":            effMode,
		"download_mode_source":     modeSource,
		"torrents_enabled":         downloads.ModeAllowsProtocol(effMode, "torrent"),
		"usenet_enabled":           downloads.ModeAllowsProtocol(effMode, "usenet"),
		"stack_mode":               downloads.StackModeVibarr,
		"downloader_mode":          effDownloader,
		"usenet_routing_mode":      downloads.RoutingModePriority,
		"torrent_routing_mode":     downloads.RoutingModePriority,
		"module_requests":          true,
		"requests_for_members":     memberReqEnabled,
		"module_media_convert":     false,
		"module_sports_creators":   false,
		"module_web_player":        true,
		"module_iptv":              false,
		"module_creators":          false,
		"module_sports":            false,
		"module_cleanup":           false,
		iptvForMembersKey:          false,
		iptvMemberStreamsKey:       iptvMemberStreamsDflt,
	}
	savedKeys := map[string]bool{}
	rows, err := s.db.Main.QueryContext(r.Context(), "SELECT key, value_json FROM settings WHERE namespace = 'general'")
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var k, raw string
			if rows.Scan(&k, &raw) == nil {
				var v any
				if json.Unmarshal([]byte(raw), &v) == nil {
					defaults[k] = v
					savedKeys[k] = true
				}
			}
		}
	}
	// Keep delivery_mode authoritative from ondemand config so settings & Watch never drift.
	if s.ondemand != nil {
		defaults["delivery_mode"] = s.ondemand.Config(r.Context()).DeliveryMode
	}
	// Always expose computed effective download_mode & booleans so inferred mode stays accurate.
	defaults["download_mode"] = effMode
	defaults["download_mode_source"] = modeSource
	defaults["torrents_enabled"] = downloads.ModeAllowsProtocol(effMode, "torrent")
	defaults["usenet_enabled"] = downloads.ModeAllowsProtocol(effMode, "usenet")
	defaults["feature_locks"] = s.cfg.Features
	defaults["media_dir_default"] = config.DefaultMediaDir()
	defaults["staging_dir_default"] = config.DefaultStagingDir()
	upgradeWorkspaceProfile(defaults, savedKeys)
	if !savedKeys["module_cleanup"] {
		// Storage Cleanup was shown by default before; rules saved back then keep running on schedule.
		var rules int
		_ = s.db.ReadMain().QueryRowContext(r.Context(), "SELECT COUNT(*) FROM cleanup_rules").Scan(&rules)
		if rules > 0 {
			defaults["module_cleanup"] = true
		}
	}
	if s.cfg.Features.DisableDesktop || defaults["desktop_locked_off"] == true {
		defaults["ui_shell_mode"] = "classic"
	}
	if s.cfg.Features.DisableIPTV {
		defaults["module_iptv"] = false
	}
	if s.cfg.Features.DisablePinnedApps {
		defaults["desktop_pinned_apps"] = []any{}
	}
	if u, ok := auth.UserFromContext(r.Context()); !ok || !hasOwnerPrivilege(u) {
		// Strict non-owner allowlist: external members & kids never receive admin paths, auth_mode, or backup/profile config.
		portalAllowed := map[string]bool{
			"instance_name":          true,
			"hosting_mode":           true,
			"media_scope":            true,
			"delivery_mode":          true,
			"server_announcement":    true,
			"show_smart_hunt_home":   true,
			"player_auto_fullscreen": true,
			"download_mode":          true,
			"torrents_enabled":       true,
			"usenet_enabled":         true,
			"stack_mode":             true,
			"downloader_mode":        true,
			"kids_allowlist_strict":  true,
		}
		// Optional owner support/donation links are visible to adults, never to child-safe profiles.
		if !ok || u.Role != "kid" {
			portalAllowed["support_link_url"] = true
			portalAllowed["support_link_label"] = true
		}
		for _, k := range workspaceModuleKeys {
			portalAllowed[k] = true
		}
		// Household accounts see Live TV in their navigation only while the owner has opened it to them.
		if on, _ := defaults[iptvForMembersKey].(bool); !on {
			defaults["module_iptv"] = false
		}
		for k := range defaults {
			if !portalAllowed[k] {
				delete(defaults, k)
			}
		}
	}
	return defaults
}

func (s *Server) pathMapStagingWarnings(ctx context.Context) []string {
	staging := s.configuredStagingDirCtx(ctx)
	if strings.TrimSpace(staging) == "" {
		return nil
	}
	baseStaging := filepath.Clean(staging)
	if realSt, err := filepath.EvalSymlinks(staging); err == nil {
		baseStaging = realSt
	}
	var raw string
	if err := s.db.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'remote_path_maps'").Scan(&raw); err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	var maps []importer.PathMap
	if json.Unmarshal([]byte(raw), &maps) != nil || len(maps) == 0 {
		return nil
	}
	var warnings []string
	for _, m := range maps {
		loc := strings.TrimSpace(m.Local)
		if loc == "" {
			continue
		}
		cmpLoc := filepath.Clean(loc)
		if realLoc, err := filepath.EvalSymlinks(loc); err == nil {
			cmpLoc = realLoc
		}
		if !player.IsContained(baseStaging, cmpLoc) {
			warnings = append(warnings, fmt.Sprintf("Local path %s for %s is outside Staging (%s); imports will be skipped until Staging or the mapping aligns.", loc, m.Remote, staging))
		}
	}
	return warnings
}

// importFinishedDownloads brings in every download that has already finished and only waits for
// its import. It runs before a protocol is switched off: stopping that protocol marks its
// unfinished downloads as failed, and a finished one must not be thrown away with them. The
// wait is bounded so a slow copy cannot hold the settings page; whatever does not fit is
// stopped like the rest.
func (s *Server) importFinishedDownloads(ctx context.Context) {
	if s.importer == nil {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	s.importer.RetryNow(false)
	if _, err := s.importer.SweepWhenFree(sctx, 25*time.Second); err != nil && !errors.Is(err, importer.ErrSweepRunning) {
		slog.Warn("import before protocol switch-off failed", "error", err)
	}
}

// syncUnpackToolDirs keeps the unpacker from ever running a helper program found inside the
// download or media folders, whose contents come from the internet.
func (s *Server) syncUnpackToolDirs(ctx context.Context) {
	dirs := []string{s.configuredStagingDirCtx(ctx), s.configuredMediaDirCtx(ctx)}
	if s.library != nil {
		if roots, err := s.library.ListRoots(ctx); err == nil {
			for _, r := range roots {
				dirs = append(dirs, r.Path)
			}
		}
	}
	unpack.ExcludeToolDirs(dirs...)
}

// workspaceSwitchImpact compares the active workspace with a proposed one (empty = unchanged) and
// counts active jobs on every protocol the switch would turn off.
func (s *Server) workspaceSwitchImpact(ctx context.Context, nextMode, nextStack string) ([]string, downloads.WorkspaceImpact) {
	prevMode, _ := downloads.EffectiveDownloadMode(ctx, s.db)
	prevStack := downloads.EffectiveStackMode(ctx, s.db)
	if nextMode == "" {
		nextMode = prevMode
	}
	if nextStack == "" {
		nextStack = prevStack
	}
	off := downloads.DisabledByWorkspaceSwitch(prevMode, prevStack, nextMode, nextStack)
	return off, s.downloads.CountActiveForProtocols(ctx, off)
}

var allowedManualJobKinds = map[string]bool{
	"system.sweep":      true,
	"system.disk_check": true,
	"movie.scan":        true,
}

// sseHeartbeatInterval keeps idle SSE streams alive well under the common 60s reverse-proxy read timeout.
var sseHeartbeatInterval = 15 * time.Second

// sseWriteTimeout ends a stream whose client stopped reading, so it cannot hold a goroutine,
// an event subscription and one of the account's stream places forever.
var sseWriteTimeout = 30 * time.Second

// sseSend writes one chunk to an event stream under a write deadline and reports whether it reached the client.
func sseSend(w http.ResponseWriter, write func()) bool {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
	write()
	return rc.Flush() == nil
}

// maxEventStreamsPerUser bounds the live event streams one account can hold (one per open tab or
// app is normal). Each stream costs a goroutine and an event subscription.
const maxEventStreamsPerUser = 16

// claimEventStream takes one of the account's stream places; release gives it back.
func (s *Server) claimEventStream(userID int64) (release func(), ok bool) {
	s.eventStreamMu.Lock()
	defer s.eventStreamMu.Unlock()
	if s.eventStreams == nil {
		s.eventStreams = map[int64]int{}
	}
	if s.eventStreams[userID] >= maxEventStreamsPerUser {
		return nil, false
	}
	s.eventStreams[userID]++
	return func() {
		s.eventStreamMu.Lock()
		defer s.eventStreamMu.Unlock()
		if s.eventStreams[userID] <= 1 {
			delete(s.eventStreams, userID)
		} else {
			s.eventStreams[userID]--
		}
	}, true
}

func (s *Server) handleSSEEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if user != nil {
		release, ok := s.claimEventStream(user.ID)
		if !ok {
			w.Header().Set("Retry-After", "30")
			writeError(w, http.StatusTooManyRequests, "too many live event streams for this account; close another tab or app")
			return
		}
		defer release()
	}
	isOwner := hasOwnerPrivilege(user)
	connectRole := ""
	if user != nil {
		connectRole = user.Role
	}
	allowEvent := func(ev events.Event) bool {
		if isOwner {
			return true
		}
		if s.allowWatchPartyOrPlayerSSE(user, ev) {
			return true
		}
		if user != nil && user.Role == "kid" {
			return false
		}
		switch ev.Type {
		case "movie.added", "tv.added":
			return true
		case "request.created", "request.approved", "request.denied":
			if user == nil || user.ID <= 0 {
				return false
			}
			by, _ := ev.Data["by"].(string)
			return by != "" && strings.EqualFold(strings.TrimSpace(by), user.Username)
		default:
			return false
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")

	// Subscribe BEFORE the Last-Event-ID replay so events published during the replay query are not lost;
	// live events already covered by the replay are skipped by ID below.
	stopCh := s.maint.StreamStopCh()
	ch, cancel := s.events.Subscribe()
	defer cancel()

	// Perform the initial replay database query while still inside the middleware's counted
	// request operation, then release the gate count BEFORE writing any bytes to the client so
	// a slow network consumer can never stall maintenance draining.
	var replayed []events.Event
	var replayedThrough int64
	var replayTruncated bool
	lastRaw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if lastRaw == "" {
		lastRaw = strings.TrimSpace(r.URL.Query().Get("last_event_id"))
	}
	if lastRaw != "" {
		if lastID, err := strconv.ParseInt(lastRaw, 10, 64); err == nil && lastID > 0 {
			const (
				sseReplayPageSize = 200
				sseReplayMaxPages = 10 // up to 2,000 missed events before signalling resync
			)
			cursor := lastID
			hitCap := false
			for page := 0; page < sseReplayMaxPages; page++ {
				missed, err := s.events.ListRecent(r.Context(), cursor, sseReplayPageSize)
				if err != nil || len(missed) == 0 {
					break
				}
				for _, ev := range missed {
					if ev.ID > cursor {
						cursor = ev.ID
					}
					if ev.ID > replayedThrough {
						replayedThrough = ev.ID
					}
					if allowEvent(ev) {
						replayed = append(replayed, ev)
					}
				}
				if len(missed) < sseReplayPageSize {
					break
				}
				if page == sseReplayMaxPages-1 {
					hitCap = true
				}
			}
			if hitCap {
				if more, err := s.events.ListRecent(r.Context(), cursor, 1); err == nil && len(more) > 0 {
					replayTruncated = true
				}
			}
		}
	}
	releaseGateOp(r.Context())

	// Send headers + a comment + any replayed events under bounded write deadlines so reverse
	// proxies and EventSource see an open stream at once without risking an unbounded write stall.
	if !sseSend(w, func() {
		_, _ = fmt.Fprint(w, "retry: 5000\n: connected\n\n")
		for _, ev := range replayed {
			writeSSE(w, ev)
		}
		if replayTruncated {
			_, _ = fmt.Fprint(w, "event: resync\ndata: {\"reason\":\"replay_truncated\"}\n\n")
		}
	}) {
		return
	}
	_ = flusher

	ticker := time.NewTicker(sseHeartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-stopCh:
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.ID > 0 && ev.ID <= replayedThrough {
				continue
			}
			if allowEvent(ev) && !sseSend(w, func() { writeSSE(w, ev) }) {
				return
			}
		case <-ticker.C:
			doneOp, ok := s.maint.TryBeginOp()
			if !ok {
				return
			}
			authorized := s.streamStillAuthorized(r, false, connectRole)
			doneOp()
			if !authorized {
				return
			}
			if !sseSend(w, func() { _, _ = fmt.Fprint(w, ": heartbeat\n\n") }) {
				return
			}
		}
	}
}

func (s *Server) handleCreateBackup(w http.ResponseWriter, r *http.Request) {
	filename, size, err := s.db.CreateVerifiedBackup(r.Context(), s.cfg.BackupsDir(), "manual")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "system.backup_created", map[string]any{"filename": filename}, "backup", filename)
	writeJSON(w, http.StatusCreated, map[string]any{
		"filename":   filename,
		"size_bytes": size,
	})
}

// runDoctor builds the Doctor report shared by the HTTP endpoint and the owner-only MCP system_doctor tool.
func (s *Server) runDoctor(ctx context.Context) diagnostics.DoctorReport {
	diskFloor := 10.0
	var rawFloor string
	if err := s.db.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'disk_floor_gb'").Scan(&rawFloor); err == nil {
		var f float64
		if json.Unmarshal([]byte(rawFloor), &f) == nil && f > 0 {
			diskFloor = f
		}
	}
	effMode, _ := downloads.EffectiveDownloadMode(ctx, s.db)
	effStack := downloads.EffectiveStackMode(ctx, s.db)
	usenetOn, torrentOn := downloads.NativeProtocols(effMode, effStack)
	var ready downloads.DownloaderReadiness
	if s.downloads != nil {
		ready = s.downloads.Readiness(ctx)
	}
	var totalIdx, healthyIdx int
	idxCounted := false
	if s.indexers != nil {
		if tot, hlth, err := s.indexers.EnabledCount(ctx); err == nil {
			totalIdx, healthyIdx, idxCounted = tot, hlth, true
		}
	}
	var vpnKS, vpnHealthy bool
	var vpnStatus string
	if s.vpnGuard != nil {
		sum := s.vpnGuard.PublicHealthSummary(ctx)
		vpnKS, _ = sum["kill_switch_enabled"].(bool)
		vpnHealthy, _ = sum["healthy"].(bool)
		vpnStatus, _ = sum["status"].(string)
	}
	return diagnostics.RunDoctorWithOptions(ctx, s.db, diagnostics.DoctorOptions{
		ConfigDir:   s.cfg.ConfigDir,
		StagingDir:  s.configuredStagingDirCtx(ctx),
		MediaDir:    s.configuredMediaDirCtx(ctx),
		DiskFloorGB: diskFloor,
		Pipeline: &diagnostics.PipelineOptions{
			MediaScope:           s.currentMediaScope(ctx),
			StackMode:            effStack,
			UsenetEnabled:        usenetOn,
			TorrentsEnabled:      torrentOn,
			ReadyUsenet:          ready.ReadyUsenet,
			ReadyTorrent:         ready.ReadyTorrent,
			EnabledIndexers:      totalIdx,
			HealthyIndexers:      healthyIdx,
			IndexersCounted:      idxCounted,
			VPNKillSwitchEnabled: vpnKS,
			VPNHealthy:           vpnHealthy,
			VPNStatus:            vpnStatus,
			BackupsDir:           s.cfg.BackupsDir(),
		},
	})
}

func (s *Server) handleValidatePath(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var body struct {
		Path            string `json:"path"`
		PairWith        string `json:"pair_with"`
		CreateIfMissing bool   `json:"create_if_missing"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	writeJSON(w, http.StatusOK, diagnostics.ValidatePath(body.Path, body.PairWith, body.CreateIfMissing))
}

func rejectKid(w http.ResponseWriter, r *http.Request) bool {
	if u, ok := auth.UserFromContext(r.Context()); ok && u.Role == "kid" {
		writeError(w, http.StatusForbidden, "not available for child accounts")
		return true
	}
	return false
}

// profileKnown reports whether a slot profile id names an existing profile; empty means the default.
func (s *Server) profileKnown(ctx context.Context, id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return true
	}
	_, ok := decision.Resolve(ctx, s.db, id)
	return ok
}

// tvFullListChunk is how many series are read per step when a list carries every episode: at a few
// hundred episodes a series that is already megabytes of rows.
const tvFullListChunk = 50

// downloadsForViewer keeps server paths, client details and raw errors (which can name LAN hosts)
// for the owner only.
func downloadsForViewer(r *http.Request, list []downloads.DownloadItem) []downloads.DownloadItem {
	if u, ok := auth.UserFromContext(r.Context()); ok && hasOwnerPrivilege(u) {
		return list
	}
	out := make([]downloads.DownloadItem, len(list))
	for i, d := range list {
		d.ClientID, d.ClientName, d.ExternalID = nil, "", ""
		d.StagingPath, d.FinalPath, d.RootID, d.LastError = "", "", "", ""
		out[i] = d
	}
	return out
}

func (s *Server) correlatedAppsQueue(ctx context.Context) ([]apps.AppQueueItem, []string) {
	snap := s.pollUnifiedQueueSnapshot(ctx, false)
	byExt := make(map[string]downloads.LiveQueueItem, len(snap.clientItems))
	for _, ci := range snap.clientItems {
		if k := strings.ToLower(strings.TrimSpace(ci.ExternalID)); k != "" {
			byExt[k] = ci
		}
	}
	out := make([]apps.AppQueueItem, len(snap.appItems))
	for i, ai := range snap.appItems {
		if ci, ok := byExt[strings.ToLower(strings.TrimSpace(ai.DownloadID))]; ok {
			ai.DownloaderMatched = true
			ai.DownloaderClient = ci.ClientName
			ai.DownloaderState = ci.State
			ai.DownloaderSpeedKBps = ci.SpeedKBps
		}
		out[i] = ai
	}
	return out, append([]string{}, snap.appErrs...)
}

// huntsRequestsItself reports whether Vibarr's own search handles approved requests, in which case
// sending them to the connected apps too would download everything twice.
func (s *Server) huntsRequestsItself(ctx context.Context) bool {
	if downloads.EffectiveStackMode(ctx, s.db) == downloads.StackModeAppsOnly || s.indexers == nil || s.downloads == nil {
		return false
	}
	// The search starts when approving adds the title to the library.
	if opts, err := s.requests.Options(ctx); err != nil || !opts.AutoAddOnApprove {
		return false
	}
	if enabled, _, err := s.indexers.EnabledCount(ctx); err != nil || enabled == 0 {
		return false
	}
	for _, proto := range []string{"usenet", "torrent"} {
		if s.downloads.ProtocolAllowed(ctx, proto) != nil {
			continue
		}
		if ok, err := s.downloads.HasClientFor(ctx, proto); err == nil && ok {
			return true
		}
	}
	return false
}

func (s *Server) forwardApprovedRequestToApps(ctx context.Context, req *requests.MediaRequest) []apps.ForwardResult {
	if s.apps == nil || req == nil {
		return nil
	}
	if s.ondemand != nil && s.ondemand.Config(ctx).DeliveryMode == ondemand.DeliveryModeOnDemand {
		return nil
	}
	if s.huntsRequestsItself(ctx) {
		return nil
	}
	results := s.apps.ForwardRequest(ctx, apps.ForwardRequestInput{
		MediaType: req.MediaType,
		Title:     req.Title,
		Year:      req.Year,
		TMDBID:    req.TMDBID,
		Targets:   req.Targets,
	})
	if len(results) == 0 {
		return nil
	}
	// The apps can take longer than the caller waits; the outcome is recorded either way.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var noteLines []string
	for _, fr := range results {
		noteStatus := "forwarded"
		if !fr.OK {
			noteStatus = "forwarding failed (check System Logs)"
		}
		noteLines = append(noteLines, fmt.Sprintf("[%s: %s]", fr.AppName, noteStatus))
		_, _ = s.events.Publish(ctx, "apps.request_forwarded", map[string]any{
			"app": fr.AppType, "name": fr.AppName, "title": req.Title, "ok": fr.OK, "status": fr.Status, "detail": fr.Detail,
		}, "request", strconv.FormatInt(req.ID, 10))
	}
	req.Notes = strings.TrimSpace(req.Notes + "\n" + strings.Join(noteLines, "\n"))
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE requests SET notes = ?, updated_at = ? WHERE id = ?", req.Notes, time.Now().UTC().Format(time.RFC3339Nano), req.ID)
		return err
	})
	s.invalidateUnifiedQueueCache()
	return results
}

func (s *Server) resolveMediaSource(r *http.Request, rawRel string) (rel string, abs string, fi os.FileInfo, status int, err error) {
	raw := strings.TrimSpace(rawRel)
	if raw == "" || len(raw) > 1024 || strings.ContainsAny(raw, "\x00\r\n") {
		return "", "", nil, http.StatusBadRequest, errors.New("rel_path is required")
	}
	for _, seg := range strings.Split(strings.ReplaceAll(raw, "\\", "/"), "/") {
		if seg == ".." {
			return "", "", nil, http.StatusForbidden, errors.New("path traversal is forbidden")
		}
	}
	rel = normalizeRelPath(raw)
	base := filepath.Base(rel)
	if strings.Contains(base, ".vibarr.tmp.") || strings.HasSuffix(base, ".vibarr.bak") {
		return "", "", nil, http.StatusBadRequest, errors.New("temporary Vibarr files cannot be inspected or transcoded")
	}
	if !player.IsVideoExt(filepath.Ext(base)) {
		return "", "", nil, http.StatusBadRequest, errors.New("not a supported video file extension")
	}
	abs, err = player.SafeResolve(s.configuredMediaDir(r), rel)
	if err != nil {
		return "", "", nil, http.StatusForbidden, err
	}
	fi, err = os.Stat(abs)
	if err != nil {
		return "", "", nil, http.StatusNotFound, errors.New("media file not found inside media_dir")
	}
	if !fi.Mode().IsRegular() {
		return "", "", nil, http.StatusBadRequest, errors.New("path is not a regular file")
	}
	return rel, abs, fi, http.StatusOK, nil
}

func (s *Server) handleOptimizerInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"hardware": media.DetectHardware(r.Context()),
		"presets":  media.AllPresets(r.Context(), s.db),
	})
}

func (s *Server) handleListConvertPresets(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, media.AllPresets(r.Context(), s.db))
}

func (s *Server) handleCreateConvertPreset(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var in media.OptimizerPreset
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	saved, err := media.SaveCustomPreset(r.Context(), s.db, in)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, media.ErrPresetBuiltin) {
			code = http.StatusConflict
		}
		writeError(w, code, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{"namespace": "transcode_presets", "preset_id": saved.ID}, "settings", saved.ID)
	writeJSON(w, http.StatusCreated, saved)
}

func (s *Server) handleUpdateConvertPreset(w http.ResponseWriter, r *http.Request) {
	id := strings.ToLower(strings.TrimSpace(r.PathValue("id")))
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing preset id")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var in media.OptimizerPreset
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	in.ID = id
	saved, err := media.SaveCustomPreset(r.Context(), s.db, in)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, media.ErrPresetBuiltin) {
			code = http.StatusConflict
		}
		writeError(w, code, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{"namespace": "transcode_presets", "preset_id": saved.ID}, "settings", saved.ID)
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleDeleteConvertPreset(w http.ResponseWriter, r *http.Request) {
	id := strings.ToLower(strings.TrimSpace(r.PathValue("id")))
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing preset id")
		return
	}
	if err := media.DeleteCustomPreset(r.Context(), s.db, id); err != nil {
		if errors.Is(err, media.ErrPresetNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		if errors.Is(err, media.ErrPresetBuiltin) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{"namespace": "transcode_presets", "deleted_id": id}, "settings", id)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (s *Server) handleListGPUs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, media.LoadGPUInventory(r.Context(), s.db))
}

func (s *Server) handleSaveGPUs(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var body struct {
		Policies []media.GPUWorkerPolicy `json:"policies"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	inv, err := media.SaveGPUWorkerPolicies(r.Context(), s.db, body.Policies)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save GPU worker policy")
		return
	}
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{"namespace": "transcode_gpus", "total_workers": inv.TotalWorkers}, "settings", "transcode_gpus")
	writeJSON(w, http.StatusOK, inv)
}

func (s *Server) handleGetConvertRules(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, media.LoadConvertRules(r.Context(), s.db))
}

func (s *Server) handleSaveConvertRules(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var in media.ConvertRules
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	saved, err := media.SaveConvertRules(r.Context(), s.db, in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{"namespace": "transcode_rules", "target_preset": saved.TargetPreset}, "settings", "transcode_rules")
	writeJSON(w, http.StatusOK, saved)
}

func cleanRelativeLibraryFolder(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	norm := strings.ReplaceAll(trimmed, "\\", "/")
	if strings.HasPrefix(norm, "/") || strings.ContainsRune(norm, '\x00') {
		return "", errors.New("invalid folder path")
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return "", errors.New("invalid folder path")
		}
	}
	norm = strings.Trim(path.Clean("/"+norm), "/")
	if norm == "." {
		return "", nil
	}
	return norm, nil
}

func (s *Server) handlePreviewConvertRules(w http.ResponseWriter, r *http.Request) {
	rule := media.LoadConvertRules(r.Context(), s.db)
	cleanFolder := ""
	// Allow optional inline rule override and folder filter without saving first
	if r.ContentLength > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		var override struct {
			media.ConvertRules
			Folder string `json:"folder"`
		}
		if err := json.NewDecoder(r.Body).Decode(&override); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
		cf, ferr := cleanRelativeLibraryFolder(override.Folder)
		if ferr != nil {
			writeError(w, http.StatusBadRequest, ferr.Error())
			return
		}
		cleanFolder = cf
		if override.TargetPreset != "" {
			resolved, ok := media.ResolvePreset(r.Context(), s.db, override.TargetPreset)
			if !ok {
				writeError(w, http.StatusBadRequest, "unknown target_preset")
				return
			}
			override.TargetPreset = resolved.ID
			rule = override.ConvertRules
		}
	}
	resolvedPreset, _ := media.ResolvePreset(r.Context(), s.db, rule.TargetPreset)
	mediaDir := s.configuredMediaDir(r)
	if mediaDir == "" {
		writeJSON(w, http.StatusOK, map[string]any{"folder": cleanFolder, "rule": rule, "scanned": 0, "matching": 0, "items": []media.ConvertCandidate{}})
		return
	}
	scanRoot := mediaDir
	if cleanFolder != "" {
		targetDir, err := player.SafeResolve(mediaDir, cleanFolder)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid folder path")
			return
		}
		st, err := os.Stat(targetDir)
		if err != nil || !st.IsDir() {
			writeError(w, http.StatusBadRequest, "folder not found in media library")
			return
		}
		scanRoot = targetDir
	}
	files, err := player.ScanLibrary(scanRoot, 60)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"folder": cleanFolder, "rule": rule, "scanned": 0, "matching": 0, "items": []media.ConvertCandidate{}})
		return
	}
	if cleanFolder != "" {
		for i := range files {
			files[i].RelPath = cleanFolder + "/" + files[i].RelPath
		}
	}
	items := make([]media.ConvertCandidate, 0, len(files))
	matching := 0
	for _, f := range files {
		abs, rerr := player.SafeResolve(mediaDir, f.RelPath)
		var inspPtr *media.InspectResult
		if rerr == nil {
			if insp, ierr := media.InspectFile(r.Context(), abs, f.RelPath); ierr == nil {
				inspPtr = &insp
			}
		}
		cand := media.EvaluateFileAgainstRuleWithPreset(rule, resolvedPreset, f.RelPath, f.Name, f.SizeBytes, inspPtr)
		if cand.Matches {
			matching++
		}
		items = append(items, cand)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"folder":   cleanFolder,
		"rule":     rule,
		"scanned":  len(files),
		"matching": matching,
		"items":    items,
	})
}

func (s *Server) handleSyncVPNPort(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		ClientID int64 `json:"client_id"`
		Port     int   `json:"port"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	port := body.Port
	if port == 0 {
		cfg := s.vpnGuard.GetConfig(r.Context())
		if strings.TrimSpace(cfg.GluetunControlURL) == "" {
			writeError(w, http.StatusBadRequest, "Gluetun Control URL is not configured")
			return
		}
		st, err := s.vpnGuard.ProbeAndRecord(r.Context(), cfg.GluetunControlURL, nil)
		if err != nil {
			writeError(w, http.StatusBadGateway, "Gluetun probe failed: "+err.Error())
			return
		}
		if !st.Connected {
			writeError(w, http.StatusServiceUnavailable, "VPN tunnel is not running — refusing to sync forwarded port")
			return
		}
		port = st.ForwardedPort
		if (port < 1024 || port > 65535) && cfg.PortForwarding && cfg.StaticForwardedPort >= 1024 && cfg.StaticForwardedPort <= 65535 {
			port = cfg.StaticForwardedPort
		}
		if port < 1024 || port > 65535 {
			msg := "Gluetun did not report an active forwarded port (port 0)"
			if st.PortForwardDetail != "" {
				msg = st.PortForwardDetail
			}
			writeError(w, http.StatusBadRequest, msg)
			return
		}
	}

	results, err := s.downloads.SyncTorrentPorts(r.Context(), body.ClientID, port)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	res := results[0]
	_, _ = s.events.Publish(r.Context(), "vpn.port_synced", map[string]any{
		"client": res.ClientName, "port": res.Port, "updated": res.Updated,
	}, "vpn", strconv.FormatInt(res.ClientID, 10))
	writeJSON(w, http.StatusOK, map[string]any{
		"client_id":     res.ClientID,
		"client_name":   res.ClientName,
		"port":          res.Port,
		"previous_port": res.PreviousPort,
		"updated":       res.Updated,
		"detail":        res.Detail,
		"results":       results,
	})
}

func estimateSavingsPct(preset media.OptimizerPreset, src media.InspectResult) int {
	if preset.VideoCodec == "copy" || len(src.Video) == 0 {
		return 0
	}
	srcCodec := strings.ToLower(src.Video[0].Codec)
	base := 40
	switch preset.VideoCodec {
	case "av1":
		base = 55
		if srcCodec == "hevc" || srcCodec == "h265" {
			base = 30
		} else if srcCodec == "av1" {
			base = 10
		}
	case "hevc":
		base = 45
		if srcCodec == "hevc" || srcCodec == "h265" {
			base = 15
		} else if srcCodec == "av1" {
			base = 0
		}
	case "h264":
		base = 20
		if srcCodec == "hevc" || srcCodec == "h265" || srcCodec == "av1" {
			base = 0
		}
	}
	if preset.MaxHeight > 0 && src.Video[0].Height > preset.MaxHeight {
		base += 15
	}
	if preset.Quality >= 28 {
		base += 10
	} else if preset.Quality > 0 && preset.Quality <= 20 {
		base -= 15
	}
	if base < 0 {
		base = 0
	}
	if base > 75 {
		base = 75
	}
	return base
}

func (s *Server) handleVPNPresets(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, vpn.BuiltinPresets())
}

func (s *Server) handleProbeGluetun(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var body struct {
		ControlURL      string  `json:"control_url"`
		GluetunAuth     *string `json:"gluetun_auth"`
		GluetunUsername *string `json:"gluetun_username"`
		GluetunAPIKey   *string `json:"gluetun_api_key"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}
	target := strings.TrimSpace(body.ControlURL)
	if target == "" {
		target = s.vpnGuard.GetConfig(r.Context()).GluetunControlURL
	}
	if _, err := vpn.NormalizeControlURL(target); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var authOverride *vpn.ControlAuth
	if body.GluetunAuth != nil || body.GluetunUsername != nil || body.GluetunAPIKey != nil {
		ao := vpn.ControlAuth{}
		if body.GluetunAuth != nil {
			ao.Mode = *body.GluetunAuth
		}
		if body.GluetunUsername != nil {
			ao.Username = *body.GluetunUsername
		}
		if body.GluetunAPIKey != nil {
			ao.Secret = *body.GluetunAPIKey
		}
		authOverride = &ao
	}
	st, err := s.vpnGuard.ProbeAndRecord(r.Context(), target, authOverride)
	if err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, vpn.ErrAuthFailed) {
			code = http.StatusUnauthorized
		}
		writeJSON(w, code, map[string]any{
			"detail": err.Error(),
			"status": st,
		})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(s.cfg.BackupsDir())
	if err != nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	type item struct {
		Filename  string `json:"filename"`
		SizeBytes int64  `json:"size_bytes"`
		Modified  string `json:"modified"`
	}
	out := []item{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".db") {
			continue
		}
		if info, err := e.Info(); err == nil {
			out = append(out, item{
				Filename:  e.Name(),
				SizeBytes: info.Size(),
				Modified:  info.ModTime().UTC().Format(time.RFC3339),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Modified > out[j].Modified })
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleWorkerStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.worker.Snapshot())
}

func (s *Server) handleWorkerSweep(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.worker.RunSweep(r.Context()))
}

func (s *Server) configuredSettingString(r *http.Request, key, fallback string) string {
	var raw string
	if err := s.db.Main.QueryRowContext(r.Context(), "SELECT value_json FROM settings WHERE namespace = 'general' AND key = ?", key).Scan(&raw); err == nil {
		var p string
		if json.Unmarshal([]byte(raw), &p) == nil && strings.TrimSpace(p) != "" {
			return strings.TrimSpace(p)
		}
	}
	return fallback
}

func (s *Server) configuredMediaDir(r *http.Request) string {
	return s.configuredMediaDirCtx(r.Context())
}

func (s *Server) configuredMediaDirCtx(ctx context.Context) string {
	var raw string
	if err := s.db.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'media_dir'").Scan(&raw); err == nil {
		var sVal string
		if json.Unmarshal([]byte(raw), &sVal) == nil && strings.TrimSpace(sVal) != "" {
			return strings.TrimSpace(sVal)
		}
	}
	return config.DefaultMediaDir()
}

// playbackRoomyBytes is about two 4K remux sessions.
const playbackRoomyBytes = 20 << 30

// playbackTempDir returns the folder for live playback segments: "transcode" in the config folder,
// because the system temp folder is often a small RAM disk. It returns "" (the system temp folder)
// when the config drive, which also holds the database, is short of space and temp has more, or when
// the folder cannot be made. Session folders left by a crash are removed first: only one server at a
// time uses a config folder, so none of them is in use.
func playbackTempDir(configDir string, freeBytes func(string) (uint64, error)) string {
	if strings.TrimSpace(configDir) == "" {
		return ""
	}
	dir := filepath.Join(configDir, "transcode")
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if e.IsDir() && strings.HasPrefix(e.Name(), "vibarr-hls-") {
				_ = os.RemoveAll(filepath.Join(dir, e.Name()))
			}
		}
	}
	if room, err := freeBytes(configDir); err == nil && room < playbackRoomyBytes {
		if tmp, err := freeBytes(os.TempDir()); err == nil && tmp > room+1<<30 {
			return ""
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		slog.Warn("playback uses the system temp folder: could not create the transcode folder", "dir", dir, "err", err)
		return ""
	}
	return dir
}

func (s *Server) configuredStagingDirCtx(ctx context.Context) string {
	var raw string
	if err := s.db.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'staging_dir'").Scan(&raw); err == nil {
		var sVal string
		if json.Unmarshal([]byte(raw), &sVal) == nil && strings.TrimSpace(sVal) != "" {
			return strings.TrimSpace(sVal)
		}
	}
	return config.DefaultStagingDir()
}

func (s *Server) configuredPathMaps(ctx context.Context) []importer.PathMap {
	var raw string
	if err := s.db.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'remote_path_maps'").Scan(&raw); err == nil {
		var out []importer.PathMap
		if json.Unmarshal([]byte(raw), &out) == nil {
			return out
		}
	}
	return nil
}

// visibleTitleIDs returns nil for owner/member (all titles visible), a populated/empty map for kid (allowlist-first),
// and an empty map for any unknown role (fail-closed).
func (s *Server) visibleTitleIDs(ctx context.Context, user *auth.User) map[int64]bool {
	if user == nil {
		return map[int64]bool{}
	}
	switch user.Role {
	case "owner", "member":
		return nil
	case "kid":
		s.syncKidTitlesFromPicks(ctx, user.ID)
		allowed := map[int64]bool{}
		rows, err := s.db.Main.QueryContext(ctx, "SELECT title_id FROM kids_title_allowlist WHERE kid_user_id = ?", user.ID)
		if err != nil {
			return allowed
		}
		defer rows.Close()
		for rows.Next() {
			var tid int64
			if rows.Scan(&tid) == nil {
				allowed[tid] = true
			}
		}
		if err := rows.Err(); err != nil {
			return map[int64]bool{}
		}
		return allowed
	default:
		return map[int64]bool{}
	}
}

func normalizeRelPath(relPath string) string {
	return strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/"), "/")
}

func (s *Server) kidCanAccessRelPath(ctx context.Context, user *auth.User, relPath string) bool {
	return s.kidCanAccessFileIn(ctx, user, "", relPath)
}

// kidRootCond limits a slots/episodes row aliased alias to one library folder (empty = main).
func kidRootCond(alias string, root library.RootID) (string, []any) {
	if root == "" {
		return library.OnMainRootSQL(alias), nil
	}
	return library.EffectiveRootSQL(alias) + " = ?", []any{string(root)}
}

// kidCanAccessFileIn reports whether user may open relPath in library folder root (empty = main).
// Uses O(log N) indexed single-path queries joined to kids_title_allowlist (never reconstructing
// full allowlists or creator path maps). Creator archives live in the main folder only.
func (s *Server) kidCanAccessFileIn(ctx context.Context, user *auth.User, root library.RootID, relPath string) bool {
	if user == nil {
		return false
	}
	if user.Role == "owner" || user.Role == "member" {
		return true
	}
	if user.Role != "kid" {
		return false
	}
	clean := normalizeRelPath(relPath)
	if clean == "" {
		return false
	}
	if root == "" {
		var hit int
		if err := s.db.ReadMain().QueryRowContext(ctx,
			"SELECT EXISTS(SELECT 1 FROM channel_items ci INNER JOIN kids_title_allowlist ka ON ka.title_id = ci.title_id WHERE ka.kid_user_id = ? AND ci.file_path = ?)",
			user.ID, clean,
		).Scan(&hit); err == nil && hit > 0 {
			return true
		}
	}
	for _, table := range []string{"slots", "episodes"} {
		cond, extra := kidRootCond("x", root)
		args := append([]any{user.ID, clean}, extra...)
		var hit int
		if err := s.db.ReadMain().QueryRowContext(ctx,
			"SELECT EXISTS(SELECT 1 FROM "+table+" x INNER JOIN kids_title_allowlist ka ON ka.title_id = x.title_id WHERE ka.kid_user_id = ? AND x.file_path = ? AND "+cond+")",
			args...,
		).Scan(&hit); err == nil && hit > 0 {
			return true
		}
	}
	return false
}

func (s *Server) kidAllowedPathsIn(ctx context.Context, user *auth.User, root library.RootID) map[string]bool {
	out := map[string]bool{}
	if user == nil {
		return out
	}
	allowedTitles := s.visibleTitleIDs(ctx, user)
	if len(allowedTitles) == 0 {
		return out
	}
	if root == "" {
		if paths, err := s.creators.AllowedFilePathsForTitles(ctx, allowedTitles); err == nil {
			for p := range paths {
				out[p] = true
			}
		}
	}
	for _, table := range []string{"slots", "episodes"} {
		cond, extra := kidRootCond("x", root)
		args := append([]any{user.ID}, extra...)
		query := "SELECT x.file_path FROM " + table + " x INNER JOIN kids_title_allowlist ka ON ka.title_id = x.title_id WHERE ka.kid_user_id = ? AND x.file_path != '' AND " + cond
		for _, p := range s.queryStrings(ctx, query, args...) {
			out[normalizeRelPath(p)] = true
		}
	}
	return out
}

func (s *Server) queryStrings(ctx context.Context, query string, args ...any) []string {
	rows, err := s.db.Main.QueryContext(ctx, query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if rows.Scan(&v) == nil {
			out = append(out, v)
		}
	}
	return out
}

const (
	playerMaxStreamsGlobal       = 24
	playerMaxStreamsPerUser      = 6
	playerMaxConcurrentSubtitles = 4
	decisionMaxCandidates        = 250
)

// acquirePlayerStreamSlot enforces both the global stream cap and the per-account cap for
// non-owners so one household account cannot exhaust server file descriptors or NAS bandwidth.
func (s *Server) acquirePlayerStreamSlot(u *auth.User) (func(), bool) {
	if s.playerStreamSem != nil {
		select {
		case s.playerStreamSem <- struct{}{}:
		default:
			return nil, false
		}
	}
	var trackUID int64
	if u != nil && !hasOwnerPrivilege(u) {
		userLimit := playerMaxStreamsPerUser
		if u.MaxStreams > 0 {
			userLimit = u.MaxStreams
			if userLimit > 8 {
				userLimit = 8
			}
		}
		s.playerStreamsMu.Lock()
		if s.playerStreams == nil {
			s.playerStreams = map[int64]int{}
		}
		if s.playerStreams[u.ID] >= userLimit {
			s.playerStreamsMu.Unlock()
			if s.playerStreamSem != nil {
				<-s.playerStreamSem
			}
			return nil, false
		}
		s.playerStreams[u.ID]++
		trackUID = u.ID
		s.playerStreamsMu.Unlock()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			if trackUID != 0 {
				s.playerStreamsMu.Lock()
				if n := s.playerStreams[trackUID] - 1; n <= 0 {
					delete(s.playerStreams, trackUID)
				} else {
					s.playerStreams[trackUID] = n
				}
				s.playerStreamsMu.Unlock()
			}
			if s.playerStreamSem != nil {
				<-s.playerStreamSem
			}
		})
	}, true
}

func (s *Server) kidCanAccessSubtitleSiblingIn(ctx context.Context, user *auth.User, root library.RootID, mediaDir, subRel string) bool {
	if user == nil || user.Role != "kid" {
		return true
	}
	subFull, err := player.SafeResolve(mediaDir, subRel)
	if err != nil {
		return false
	}
	subStem := strings.ToLower(strings.TrimSuffix(filepath.Base(subFull), filepath.Ext(subFull)))
	dir := filepath.Dir(subFull)
	relDir := path.Dir(normalizeRelPath(subRel))
	if s.kidCanAccessVideoMatchingSubtitle(ctx, user, root, dir, relDir, subStem) {
		return true
	}
	// Sidecars in a Subs/ or Subtitles/ folder belong to the videos one level up, as the library lists them.
	switch strings.ToLower(filepath.Base(dir)) {
	case "subs", "subtitles", "sub":
		return relDir != "." && s.kidCanAccessVideoMatchingSubtitle(ctx, user, root, filepath.Dir(dir), path.Dir(relDir), subStem)
	}
	return false
}

func (s *Server) kidCanAccessVideoMatchingSubtitle(ctx context.Context, user *auth.User, root library.RootID, dir, relDir, subStem string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	videoCount := 0
	soleVidRel := ""
	for _, de := range entries {
		if de.IsDir() || !player.IsVideoExt(filepath.Ext(de.Name())) || player.IsWorkFile(de.Name()) {
			continue
		}
		vidRel := de.Name()
		if relDir != "" && relDir != "." {
			vidRel = relDir + "/" + de.Name()
		}
		videoCount++
		soleVidRel = vidRel
		vidStem := strings.ToLower(strings.TrimSuffix(de.Name(), filepath.Ext(de.Name())))
		if subStem == vidStem || strings.HasPrefix(subStem, vidStem+".") || strings.HasPrefix(subStem, vidStem+"_") || strings.HasPrefix(subStem, vidStem+"-") || strings.HasPrefix(subStem, vidStem+" ") {
			if s.kidCanAccessFileIn(ctx, user, root, vidRel) {
				return true
			}
		}
	}
	// Mirror player.ScanLibraryAllowed: in single-video movie folders, generically named sidecars
	// (e.g. English.srt or Subs/2_English.srt) belong to that sole video.
	return videoCount == 1 && s.kidCanAccessFileIn(ctx, user, root, soleVidRel)
}

type continueItem struct {
	ItemID    string  `json:"item_id,omitempty"`
	StreamURL string  `json:"stream_url,omitempty"`
	RootID    string  `json:"root_id,omitempty"`
	RelPath   string  `json:"rel_path"`
	Name      string  `json:"name"`
	Title     string  `json:"title"`
	Year      int     `json:"year"`
	PosterURL string  `json:"poster_url"`
	MediaType string  `json:"media_type"`
	Season    int     `json:"season"`
	Episode   int     `json:"episode"`
	PositionS float64 `json:"position_s"`
	DurationS float64 `json:"duration_s"`
	Percent   int     `json:"percent"`
	UpdatedAt string  `json:"updated_at"`
}

func (s *Server) continueWatchingForUser(ctx context.Context, user *auth.User) ([]continueItem, error) {
	if user == nil || user.ID <= 0 {
		return []continueItem{}, nil
	}
	mainRoot := s.configuredMediaDirCtx(ctx)

	rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT COALESCE(wp.root_id, ''), wp.rel_path, wp.media_type, wp.position_s, wp.duration_s, wp.updated_at, "+
			"COALESCE(t.title, ''), COALESCE(t.year, 0), COALESCE(t.poster_url, ''), "+
			"COALESCE(ep.season_number, 0), COALESCE(ep.episode_number, 0) "+
			"FROM watch_progress wp "+
			"LEFT JOIN titles t ON t.id = wp.title_id "+
			"LEFT JOIN episodes ep ON ep.id = wp.episode_id "+
			"WHERE wp.user_id = ? AND wp.completed = 0 AND wp.position_s >= 30 "+
			"ORDER BY wp.updated_at DESC LIMIT 20",
		user.ID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var raw []continueItem
	for rows.Next() {
		var it continueItem
		if rows.Scan(&it.RootID, &it.RelPath, &it.MediaType, &it.PositionS, &it.DurationS, &it.UpdatedAt, &it.Title, &it.Year, &it.PosterURL, &it.Season, &it.Episode) == nil {
			it.Name = filepath.Base(it.RelPath)
			if it.Title == "" {
				it.Title = strings.TrimSuffix(it.Name, filepath.Ext(it.Name))
			}
			if it.DurationS > 0 {
				pct := int(math.Round((it.PositionS / it.DurationS) * 100))
				if pct < 1 {
					pct = 1
				}
				if pct > 99 {
					pct = 99
				}
				it.Percent = pct
			}
			raw = append(raw, it)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// Re-check kid access and file existence per library root after closing rows.
	mainRootID := ""
	if s.library != nil {
		if mr, merr := s.library.MainRoot(ctx); merr == nil {
			mainRootID = string(mr.ID)
		}
	}
	items := make([]continueItem, 0, len(raw))
	for _, it := range raw {
		rootDir := mainRoot
		scope := library.RootID(strings.TrimSpace(it.RootID))
		if scope != "" && s.library != nil {
			rf, rerr := s.library.Root(ctx, scope)
			if rerr != nil {
				continue
			}
			if !rf.IsMain {
				rootDir = rf.Path
			} else {
				it.RootID = mainRootID
				scope = ""
			}
		} else if mainRootID != "" {
			// Expose the concrete main root ID so Play and Delete always target the main copy unambiguously.
			it.RootID = mainRootID
		}
		if isPlayerSamplePath(it.RelPath) {
			continue
		}
		if !s.kidCanAccessFileIn(ctx, user, scope, it.RelPath) {
			continue
		}
		if full, err := player.SafeResolve(rootDir, it.RelPath); err == nil {
			if fi, serr := os.Stat(full); serr == nil && fi.Mode().IsRegular() {
				items = append(items, it)
			}
		}
	}
	return items, nil
}

// applyConfiguredTimezone makes daily and weekly schedules follow the time zone chosen in Settings.
func (s *Server) applyConfiguredTimezone(ctx context.Context) {
	if s.scheduler == nil {
		return
	}
	loc := time.Local
	var raw, name string
	if err := s.db.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'timezone'").Scan(&raw); err == nil {
		if json.Unmarshal([]byte(raw), &name) == nil && strings.TrimSpace(name) != "" {
			if parsed, err := time.LoadLocation(strings.TrimSpace(name)); err == nil {
				loc = parsed
			}
		}
	}
	s.scheduler.SetLocation(loc)
}

// setSessionCookie keeps the browser signed in for as long as the session lasts. A browser set up for
// household profiles is shared, so there the sign-in ends when the browser closes.
func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	maxAge := int(s.auth.SessionTTL().Seconds())
	if s.hasValidHouseholdCookie(r) {
		maxAge = 0
	}
	s.writeSessionCookie(w, r, token, maxAge)
}

func (s *Server) writeSessionCookie(w http.ResponseWriter, r *http.Request, token string, maxAge int) {
	secure := s.cfg.CookieSecure
	if s.hosting != nil {
		secure = s.hosting.shouldUseSecureCookie(r, s.cfg.CookieSecure)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
}

func writeSSE(w http.ResponseWriter, ev events.Event) {
	b, _ := json.Marshal(ev)
	if ev.ID > 0 {
		_, _ = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.ID, ev.Type, b)
	} else {
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, b)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"detail": msg})
}

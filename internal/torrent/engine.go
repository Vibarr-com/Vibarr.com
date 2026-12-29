package torrent

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	stateFileName     = "torrent_state.json"
	metaDirName       = "torrent_meta"
	maxTorrents       = 1000
	maxStateFileBytes = 64 << 20
	maxIncomingShakes = 64
	maxShakesPerHost  = 8
	stateSaveEvery    = 30 * time.Second
	finalSaveMax      = 20 * time.Second
	vpnCacheFor       = 30 * time.Second
	vpnRecheckEvery   = 2 * time.Second
)

var (
	ErrDisabled = errors.New("the built-in torrent engine is turned off")
	ErrClosed   = errors.New("the built-in torrent engine has shut down")
	ErrNotFound = errors.New("torrent not found")
	ErrTooMany  = errors.New("too many torrents; remove finished ones first")

	errBeingRemoved = errors.New("this torrent is being removed")
)

// EngineConfig is the owner's built-in torrent settings.
type EngineConfig struct {
	Enabled            bool    `json:"enabled"`
	ListenPort         int     `json:"listen_port"`
	MaxPeersPerTorrent int     `json:"max_peers_per_torrent"`
	MaxActiveDownloads int     `json:"max_active_downloads"`
	MaxActiveSeeds     int     `json:"max_active_seeds"`
	DownloadLimitKBps  int     `json:"download_limit_kbps"`
	UploadLimitKBps    int     `json:"upload_limit_kbps"`
	DefaultSeedRatio   float64 `json:"default_seed_ratio"`
	DefaultSeedMinutes int     `json:"default_seed_minutes"`
	StopOnSeedLimit    bool    `json:"stop_on_seed_limit"`
	EnablePEX          bool    `json:"enable_pex"`
	RequireVPN         bool    `json:"require_vpn"`
	SaveDir            string  `json:"save_dir"`
	PrivateOnlyNoPEX   bool    `json:"private_only_no_pex"`
}

// DefaultConfig returns the safe defaults: off, VPN required, PEX off for private torrents.
func DefaultConfig() EngineConfig {
	return EngineConfig{
		ListenPort:         51413,
		MaxPeersPerTorrent: 50,
		MaxActiveDownloads: 4,
		MaxActiveSeeds:     8,
		DefaultSeedRatio:   1.5,
		DefaultSeedMinutes: 1440,
		StopOnSeedLimit:    true,
		EnablePEX:          true,
		RequireVPN:         true,
		PrivateOnlyNoPEX:   true,
	}
}

// Validate checks every field and cleans SaveDir.
func (c *EngineConfig) Validate() error {
	switch {
	case c.ListenPort != 0 && (c.ListenPort < 1024 || c.ListenPort > 65535):
		return errors.New("listen_port must be between 1024 and 65535")
	case c.MaxPeersPerTorrent < 10 || c.MaxPeersPerTorrent > 200:
		return errors.New("max_peers_per_torrent must be between 10 and 200")
	case c.MaxActiveDownloads < 1 || c.MaxActiveDownloads > 16:
		return errors.New("max_active_downloads must be between 1 and 16")
	case c.MaxActiveSeeds < 1 || c.MaxActiveSeeds > 32:
		return errors.New("max_active_seeds must be between 1 and 32")
	case c.DownloadLimitKBps < 0 || c.DownloadLimitKBps > 10_000_000:
		return errors.New("download_limit_kbps must be between 0 and 10000000")
	case c.UploadLimitKBps < 0 || c.UploadLimitKBps > 10_000_000:
		return errors.New("upload_limit_kbps must be between 0 and 10000000")
	case math.IsNaN(c.DefaultSeedRatio) || c.DefaultSeedRatio < 0 || c.DefaultSeedRatio > 50:
		return errors.New("default_seed_ratio must be between 0 and 50")
	case c.DefaultSeedMinutes < 0 || c.DefaultSeedMinutes > 43200:
		return errors.New("default_seed_minutes must be between 0 and 43200")
	}
	c.SaveDir = strings.TrimSpace(c.SaveDir)
	if c.SaveDir != "" {
		if strings.ContainsRune(c.SaveDir, 0) || !filepath.IsAbs(c.SaveDir) {
			return errors.New("save_dir must be an absolute folder path")
		}
		c.SaveDir = filepath.Clean(c.SaveDir)
	}
	return nil
}

// Options wires the engine into its host. Every field is optional.
type Options struct {
	// ConfigDir holds torrent_state.json and saved metadata; empty keeps state in memory only.
	ConfigDir string
	// DefaultSaveDir is used when EngineConfig.SaveDir is empty.
	DefaultSaveDir func() string
	// VPNCheck reports whether the VPN tunnel is up. With RequireVPN on, a nil check or a
	// false answer blocks every announce, dial and incoming connection.
	VPNCheck func(ctx context.Context) (bool, string)
	// IncomingAddrCheck, when set and RequireVPN is enabled (and AllowLocal is false), verifies
	// that an accepted peer socket arrived on an approved local interface address.
	IncomingAddrCheck func(local netip.Addr) bool
	// AllowLocal permits loopback and private trackers and loopback peers (tests only).
	AllowLocal bool
	// ListenHost is the address the peer listener binds; empty means every interface.
	ListenHost   string
	TickInterval time.Duration
	Logger       *slog.Logger
	// OnCompleted is called on its own goroutine once a torrent has every piece on disk.
	OnCompleted func(infoHash string)
	// MetadataTimeout fails a magnet that receives no metadata for this long (default 15 minutes).
	MetadataTimeout time.Duration
}

// AddOptions are per-torrent choices made when a torrent is added.
type AddOptions struct {
	Title       string
	Category    string
	SeedRatio   *float64
	SeedMinutes *int
	Paused      bool
}

// TorrentStatus is a snapshot of one torrent.
type TorrentStatus struct {
	InfoHash     string  `json:"info_hash"`
	Name         string  `json:"name"`
	Title        string  `json:"title,omitempty"`
	Category     string  `json:"category,omitempty"`
	State        string  `json:"state"`
	Error        string  `json:"error,omitempty"`
	Progress     float64 `json:"progress"`
	TotalBytes   int64   `json:"total_bytes"`
	DoneBytes    int64   `json:"done_bytes"`
	Downloaded   int64   `json:"downloaded"`
	Uploaded     int64   `json:"uploaded"`
	DownloadRate int64   `json:"download_rate"`
	UploadRate   int64   `json:"upload_rate"`
	Ratio        float64 `json:"ratio"`
	Peers        int     `json:"peers"`
	Seeds        int     `json:"seeds"`
	TrackerSeeds int     `json:"tracker_seeds"`
	TrackerPeers int     `json:"tracker_peers"`
	TrackerError string  `json:"tracker_error,omitempty"`
	ETASeconds   int64   `json:"eta_seconds"`
	AddedAt      int64   `json:"added_at"`
	CompletedAt  int64   `json:"completed_at,omitempty"`
	SeedSeconds  int64   `json:"seed_seconds"`
	ContentPath  string  `json:"content_path,omitempty"`
	Private      bool    `json:"private"`
	Complete     bool    `json:"complete"`
	VPNBlocked   bool    `json:"vpn_blocked,omitempty"`
}

// EngineStats summarises the engine.
type EngineStats struct {
	Enabled         bool   `json:"enabled"`
	Running         bool   `json:"running"`
	Listening       bool   `json:"listening"`
	ListenPort      int    `json:"listen_port"`
	Torrents        int    `json:"torrents"`
	Active          int    `json:"active"`
	Downloading     int    `json:"downloading"`
	Seeding         int    `json:"seeding"`
	Peers           int    `json:"peers"`
	DownloadRate    int64  `json:"download_rate"`
	UploadRate      int64  `json:"upload_rate"`
	TotalDownloaded int64  `json:"total_downloaded"`
	TotalUploaded   int64  `json:"total_uploaded"`
	VPNRequired     bool   `json:"vpn_required"`
	VPNOK           bool   `json:"vpn_ok"`
	VPNReason       string `json:"vpn_reason,omitempty"`
}

// Engine manages every built-in torrent. It starts no goroutine or listener while it is turned
// off or has no active torrent. Lock order: a torrent's lock may be taken before e.mu, never after.
type Engine struct {
	opts Options

	mu         sync.Mutex
	cfg        EngineConfig
	torrents   map[InfoHash]*torrent
	order      []InfoHash
	removing   map[InfoHash]bool // torrents whose files are being deleted
	checks     map[InfoHash]*fileCheck
	loaded     bool
	loading    bool
	unread     bool // the saved list exists but could not be loaded
	closed     bool
	loopActive bool
	loopStop   chan struct{}
	listener   net.Listener
	listenFail time.Time

	schedMu sync.Mutex
	loopWG  sync.WaitGroup
	netWG   sync.WaitGroup
	shakes  chan struct{}

	shakeMu    sync.Mutex
	shakeHosts map[netip.Prefix]int
	shakeConns map[net.Conn]struct{}
	shakeStop  bool

	peerID      [20]byte
	announceKey uint32
	tracker     *TrackerClient
	downBucket  *tokenBucket
	upBucket    *tokenBucket
	totalDown   atomic.Int64
	totalUp     atomic.Int64
	listenPort  atomic.Int32
	cfgPort     atomic.Int32

	vpnMu     sync.Mutex
	vpnFn     func(ctx context.Context) (bool, string)
	vpnOK     bool
	vpnReason string
	vpnAt     time.Time

	dirty    atomic.Bool
	saving   atomic.Bool
	saveMu   sync.Mutex
	lastSave time.Time
}

// fileCheck is a check of a torrent that is not running.
type fileCheck struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// New creates an idle engine with the default (off) configuration.
func New(opts Options) *Engine {
	if opts.TickInterval <= 0 {
		opts.TickInterval = time.Second
	}
	if opts.MetadataTimeout <= 0 {
		opts.MetadataTimeout = defaultMetadataTimeout
	}
	e := &Engine{
		opts:       opts,
		cfg:        DefaultConfig(),
		torrents:   map[InfoHash]*torrent{},
		removing:   map[InfoHash]bool{},
		checks:     map[InfoHash]*fileCheck{},
		tracker:    NewTrackerClient(opts.AllowLocal),
		downBucket: &tokenBucket{},
		upBucket:   &tokenBucket{},
		shakes:     make(chan struct{}, maxIncomingShakes),
		shakeHosts: map[netip.Prefix]int{},
		shakeConns: map[net.Conn]struct{}{},
		vpnFn:      opts.VPNCheck,
	}
	copy(e.peerID[:], "-VB0100-")
	_, _ = rand.Read(e.peerID[8:])
	e.announceKey = randomUint32()
	e.cfgPort.Store(int32(e.cfg.ListenPort))
	return e
}

// SetVPNCheck replaces the VPN gate callback.
func (e *Engine) SetVPNCheck(fn func(ctx context.Context) (bool, string)) {
	e.vpnMu.Lock()
	e.vpnFn = fn
	e.vpnAt = time.Time{}
	e.vpnMu.Unlock()
}

func (e *Engine) metadataTimeout() time.Duration { return e.opts.MetadataTimeout }

func (e *Engine) notifyCompleted(hash InfoHash) {
	if fn := e.opts.OnCompleted; fn != nil {
		go fn(hash.Hex())
	}
}

func (e *Engine) logWarn(msg string, args ...any) {
	l := e.opts.Logger
	if l == nil {
		l = slog.Default()
	}
	l.Warn(msg, args...)
}

// Config returns the current configuration.
func (e *Engine) Config() EngineConfig {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg
}

// ListenPort is the port peers can reach, or the configured port when not listening.
func (e *Engine) ListenPort() int {
	if p := e.listenPort.Load(); p > 0 {
		return int(p)
	}
	return int(e.cfgPort.Load())
}

func (e *Engine) saveDir() string {
	cfg := e.Config()
	if cfg.SaveDir != "" {
		return cfg.SaveDir
	}
	if e.opts.DefaultSaveDir != nil {
		return strings.TrimSpace(e.opts.DefaultSaveDir())
	}
	return ""
}

// ApplyConfig validates and applies cfg live.
func (e *Engine) ApplyConfig(cfg EngineConfig) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return ErrClosed
	}
	old := e.cfg
	e.cfg = cfg
	e.cfgPort.Store(int32(cfg.ListenPort))
	if old.ListenPort != cfg.ListenPort {
		e.listenFail = time.Time{}
	}
	e.mu.Unlock()
	e.downBucket.SetRate(int64(cfg.DownloadLimitKBps) * 1024)
	e.upBucket.SetRate(int64(cfg.UploadLimitKBps) * 1024)
	e.vpnMu.Lock()
	e.vpnAt = time.Time{}
	e.vpnMu.Unlock()
	if cfg.Enabled {
		e.ensureLoaded()
	}
	if !cfg.Enabled || old.ListenPort != cfg.ListenPort {
		e.closeListener()
	}
	e.reschedule()
	return nil
}

func (e *Engine) ensureLoaded() {
	e.mu.Lock()
	if e.loaded {
		e.mu.Unlock()
		return
	}
	e.loaded, e.loading = true, true
	e.mu.Unlock()
	readable := e.loadState()
	e.mu.Lock()
	e.loading, e.unread = false, !readable
	e.mu.Unlock()
	e.saveStateIfDirty(true)
}

func (e *Engine) lookup(hash InfoHash) *torrent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.torrents[hash]
}

func (e *Engine) find(hexHash string) (*torrent, error) {
	h, err := ParseInfoHash(hexHash)
	if err != nil {
		return nil, err
	}
	e.ensureLoaded()
	t := e.lookup(h)
	if t == nil {
		return nil, ErrNotFound
	}
	return t, nil
}

func (e *Engine) ordered() []*torrent {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]*torrent, 0, len(e.order))
	for _, h := range e.order {
		if t := e.torrents[h]; t != nil {
			out = append(out, t)
		}
	}
	return out
}

func (e *Engine) checkAdd() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ErrClosed
	}
	if !e.cfg.Enabled {
		return ErrDisabled
	}
	return nil
}

// AddTorrentBytes adds a .torrent file. Adding a torrent that is already present returns it.
func (e *Engine) AddTorrentBytes(data []byte, opts AddOptions) (TorrentStatus, error) {
	if err := e.checkAdd(); err != nil {
		return TorrentStatus{}, err
	}
	mi, err := ParseMetaInfo(data)
	if err != nil {
		return TorrentStatus{}, err
	}
	e.ensureLoaded()
	t, existing, err := e.register(mi.InfoHash, opts, mi.Name, mi.Trackers)
	if err != nil {
		return TorrentStatus{}, err
	}
	if existing {
		return e.adoptInfo(t, mi)
	}
	t.mu.Lock()
	if err := t.setInfoLocked(mi); err != nil {
		t.mu.Unlock()
		e.unregister(mi.InfoHash)
		return TorrentStatus{}, fmt.Errorf("could not prepare the save folder: %s", cleanErr(err))
	}
	if t.store.AnyFileExists() {
		t.needsCheck = true
	}
	t.mu.Unlock()
	e.saveInfo(mi.InfoHash, mi.InfoBytes)
	e.saveState()
	e.reschedule()
	return t.status(), nil
}

// adoptInfo gives a torrent that was added as a magnet and still has no metadata the
// metadata from its .torrent file.
func (e *Engine) adoptInfo(t *torrent, mi *MetaInfo) (TorrentStatus, error) {
	e.schedMu.Lock()
	t.mu.Lock()
	if t.info != nil {
		t.mu.Unlock()
		e.schedMu.Unlock()
		return t.status(), nil
	}
	t.mu.Unlock()
	e.stopTorrent(t, false)
	t.mu.Lock()
	if err := t.setInfoLocked(mi); err != nil {
		t.mu.Unlock()
		e.schedMu.Unlock()
		e.reschedule()
		return TorrentStatus{}, fmt.Errorf("could not prepare the save folder: %s", cleanErr(err))
	}
	if t.store != nil && t.store.AnyFileExists() {
		t.needsCheck = true
	}
	if t.errMsg == metadataTimeoutMsg {
		t.errMsg = ""
	}
	t.mu.Unlock()
	e.schedMu.Unlock()
	e.saveInfo(mi.InfoHash, mi.InfoBytes)
	e.saveState()
	e.reschedule()
	return t.status(), nil
}

// AddMagnet adds a magnet link; the metadata is fetched from peers.
func (e *Engine) AddMagnet(uri string, opts AddOptions) (TorrentStatus, error) {
	if err := e.checkAdd(); err != nil {
		return TorrentStatus{}, err
	}
	m, err := ParseMagnet(uri)
	if err != nil {
		return TorrentStatus{}, err
	}
	e.ensureLoaded()
	t, existing, err := e.register(m.InfoHash, opts, m.Name, m.Trackers)
	if err != nil || existing {
		return e.statusOrErr(t, err)
	}
	e.saveState()
	e.reschedule()
	return t.status(), nil
}

func (e *Engine) statusOrErr(t *torrent, err error) (TorrentStatus, error) {
	if err != nil {
		return TorrentStatus{}, err
	}
	return t.status(), nil
}

func (e *Engine) register(hash InfoHash, opts AddOptions, name string, trackers []string) (*torrent, bool, error) {
	e.mu.Lock()
	if t := e.torrents[hash]; t != nil {
		removing := e.removing[hash]
		e.mu.Unlock()
		if removing {
			return nil, false, errBeingRemoved
		}
		t.mu.Lock()
		known := len(t.trackers)
		t.trackers = cleanTrackers(append(t.trackers, trackers...))
		added := len(t.trackers) > known
		t.mu.Unlock()
		if added {
			t.signal()
		}
		return t, true, nil
	}
	defer e.mu.Unlock()
	if len(e.torrents) >= maxTorrents {
		return nil, false, ErrTooMany
	}
	t := newTorrent(e, hash)
	t.name = name
	t.title = strings.TrimSpace(sanitizeText(opts.Title))
	t.category = strings.TrimSpace(sanitizeText(opts.Category))
	t.trackers = trackers
	t.paused = opts.Paused
	t.seedRatio, t.seedMinutes = opts.SeedRatio, opts.SeedMinutes
	if e.cfg.SaveDir != "" {
		t.saveDir = e.cfg.SaveDir
	} else if e.opts.DefaultSaveDir != nil {
		t.saveDir = strings.TrimSpace(e.opts.DefaultSaveDir())
	}
	if t.saveDir == "" {
		return nil, false, errors.New("no save folder is configured")
	}
	e.torrents[hash] = t
	e.order = append(e.order, hash)
	return t, false, nil
}

func (e *Engine) unregister(hash InfoHash) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.torrents, hash)
	for i, h := range e.order {
		if h == hash {
			e.order = append(e.order[:i], e.order[i+1:]...)
			break
		}
	}
}

// Pause stops a torrent and keeps it paused until Resume.
func (e *Engine) Pause(hash string) error {
	t, err := e.find(hash)
	if err != nil {
		return err
	}
	e.schedMu.Lock()
	t.mu.Lock()
	t.paused = true
	t.mu.Unlock()
	e.stopTorrent(t, true)
	e.schedMu.Unlock()
	e.markDirty()
	e.reschedule()
	return nil
}

// Resume restarts a paused, finished or failed torrent.
func (e *Engine) Resume(hash string) error {
	t, err := e.find(hash)
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.paused, t.stopped, t.errMsg, t.limitTicks = false, false, "", 0
	t.mu.Unlock()
	e.markDirty()
	e.reschedule()
	return nil
}

// PauseAll pauses every torrent; PauseAll(false) resumes the paused ones.
func (e *Engine) PauseAll(pause bool) {
	e.ensureLoaded()
	e.schedMu.Lock()
	for _, t := range e.ordered() {
		t.mu.Lock()
		if pause {
			t.paused = true
		} else if t.paused {
			t.paused, t.errMsg = false, ""
		}
		t.mu.Unlock()
		if pause {
			e.stopTorrent(t, true)
		}
	}
	e.schedMu.Unlock()
	e.markDirty()
	e.reschedule()
}

// Remove drops a torrent, optionally deleting its downloaded files. When the files cannot be
// deleted the torrent stays, stopped with an error, so the removal can be tried again.
func (e *Engine) Remove(hash string, deleteFiles bool) error {
	t, err := e.find(hash)
	if err != nil {
		return err
	}
	e.mu.Lock()
	if e.removing[t.hash] {
		e.mu.Unlock()
		return errBeingRemoved
	}
	e.removing[t.hash] = true
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.removing, t.hash)
		e.mu.Unlock()
		e.saveState()
		e.reschedule()
	}()
	e.schedMu.Lock()
	t.mu.Lock()
	t.paused = true
	t.mu.Unlock()
	e.stopTorrent(t, true)
	e.schedMu.Unlock()
	t.mu.Lock()
	if t.store != nil {
		t.store.Close()
	}
	saveDir := t.saveDir
	t.mu.Unlock()
	if deleteFiles && saveDir != "" {
		if err := removeTorrentDir(saveDir, t.hash); err != nil {
			t.mu.Lock()
			// Not left paused: resuming all paused torrents must not download it again.
			t.paused, t.needsCheck = false, true
			t.errMsg = "could not delete the files: " + cleanErr(err)
			t.mu.Unlock()
			return err
		}
	}
	if dir := e.metaDir(); dir != "" {
		_ = os.Remove(filepath.Join(dir, t.hash.Hex()+".info"))
	}
	e.unregister(t.hash)
	return nil
}

// Recheck verifies every piece on disk again. The check runs in the background; asking again
// while one is running changes nothing.
func (e *Engine) Recheck(hash string) error {
	t, err := e.find(hash)
	if err != nil {
		return err
	}
	e.schedMu.Lock()
	t.mu.Lock()
	hasInfo, checking := t.info != nil, t.checking
	t.mu.Unlock()
	if !hasInfo || checking {
		e.schedMu.Unlock()
		if !hasInfo {
			return errors.New("the torrent's metadata has not arrived yet")
		}
		return nil
	}
	e.stopTorrent(t, false)
	t.mu.Lock()
	t.needsCheck = true
	runsNow := e.Config().Enabled && t.eligibleLocked()
	t.mu.Unlock()
	if !runsNow {
		err = e.startCheck(t)
	}
	e.schedMu.Unlock()
	if runsNow {
		e.reschedule()
	}
	return err
}

// startCheck checks a torrent that is not running. The caller holds schedMu.
func (e *Engine) startCheck(t *torrent) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ErrClosed
	}
	if e.removing[t.hash] {
		return errBeingRemoved
	}
	c := &fileCheck{done: make(chan struct{})}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	e.checks[t.hash] = c
	t.checking = true
	go func() {
		defer close(c.done)
		defer c.cancel()
		t.check(c.ctx)
		e.mu.Lock()
		if e.checks[t.hash] == c {
			delete(e.checks, t.hash)
		}
		e.mu.Unlock()
	}()
	return nil
}

// cancelCheck stops the check startCheck began, if one is running, and waits for it to end.
func (e *Engine) cancelCheck(t *torrent) {
	e.mu.Lock()
	c := e.checks[t.hash]
	e.mu.Unlock()
	if c == nil {
		return
	}
	c.cancel()
	<-c.done
	t.mu.Lock()
	t.checking = false
	t.mu.Unlock()
}

// Get returns one torrent's status.
func (e *Engine) Get(hash string) (TorrentStatus, error) {
	t, err := e.find(hash)
	if err != nil {
		return TorrentStatus{}, err
	}
	return t.status(), nil
}

// List returns every torrent in the order they were added.
func (e *Engine) List() []TorrentStatus {
	e.mu.Lock()
	loaded := e.loaded
	e.mu.Unlock()
	if !loaded && e.Config().Enabled {
		e.ensureLoaded()
	}
	out := []TorrentStatus{}
	for _, t := range e.ordered() {
		out = append(out, t.status())
	}
	return out
}

// Stats summarises the engine.
func (e *Engine) Stats() EngineStats {
	cfg := e.Config()
	e.mu.Lock()
	running := e.loopActive
	listening := e.listener != nil
	e.mu.Unlock()
	st := EngineStats{
		Enabled: cfg.Enabled, Running: running, Listening: listening, ListenPort: e.ListenPort(),
		TotalDownloaded: e.totalDown.Load(), TotalUploaded: e.totalUp.Load(), VPNRequired: cfg.RequireVPN,
	}
	for _, s := range e.List() {
		st.Torrents++
		st.Peers += s.Peers
		st.DownloadRate += s.DownloadRate
		st.UploadRate += s.UploadRate
		switch s.State {
		case "downloading", "metadata", "checking":
			st.Downloading++
			st.Active++
		case "seeding":
			st.Seeding++
			st.Active++
		}
	}
	e.vpnMu.Lock()
	st.VPNOK, st.VPNReason = e.vpnOK || !cfg.RequireVPN, e.vpnReason
	if !cfg.RequireVPN {
		st.VPNReason = ""
	}
	e.vpnMu.Unlock()
	return st
}

func (t *torrent) status() TorrentStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := TorrentStatus{
		InfoHash: t.hash.Hex(), Name: t.name, Title: t.title, Category: t.category,
		State: t.stateLocked(), Error: t.errMsg,
		Downloaded: t.downloaded.Load(), Uploaded: t.uploaded.Load(),
		DownloadRate: int64(t.downRate), UploadRate: int64(t.upRate),
		Peers: len(t.peers), Seeds: t.seedCountLocked(),
		TrackerSeeds: t.trackerSeeds, TrackerPeers: t.trackerPeers, TrackerError: t.trackerErr,
		AddedAt: t.addedAt.Unix(), SeedSeconds: int64(t.seedSeconds), VPNBlocked: t.vpnBlocked && t.running.Load(),
	}
	if !t.completedAt.IsZero() {
		s.CompletedAt = t.completedAt.Unix()
	}
	if t.checking && !t.running.Load() {
		s.State = "checking"
	}
	if s.Name == "" {
		s.Name = t.hash.Hex()
	}
	if t.info != nil {
		s.TotalBytes, s.DoneBytes = t.info.TotalLength, t.doneBytes
		s.Progress = float64(t.doneBytes) / float64(t.info.TotalLength)
		s.Private = t.info.Private
		// A torrent that stopped on a write error and waits to be checked again is not finished.
		s.Complete = t.completeLocked() && !(t.needsCheck && t.errMsg != "")
		s.Ratio = math.Round(float64(s.Uploaded)/float64(t.info.TotalLength)*1000) / 1000
		if t.store != nil {
			s.ContentPath = t.store.ContentPath()
		}
		if rem := t.info.TotalLength - t.doneBytes; rem > 0 && t.downRate > 1 {
			s.ETASeconds = int64(float64(rem) / t.downRate)
		}
	}
	if s.State == "paused" || s.State == "completed" || s.State == "queued" {
		s.DownloadRate, s.UploadRate, s.ETASeconds = 0, 0, 0
	}
	return s
}

// reschedule starts and stops torrents so the active download and seed limits hold. While the
// engine is off every torrent that would otherwise run shows as queued.
func (e *Engine) reschedule() {
	e.schedMu.Lock()
	defer e.schedMu.Unlock()
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	cfg := e.cfg
	removing := maps.Clone(e.removing)
	e.mu.Unlock()
	var toStart, toStop []*torrent
	downloads, seeds := 0, 0
	for _, t := range idleLast(e.ordered()) {
		t.mu.Lock()
		eligible := t.eligibleLocked() && !removing[t.hash]
		running := t.running.Load()
		// A check in the background ends with another reschedule, which starts the torrent.
		want := cfg.Enabled && eligible && (running || !t.checking)
		if want {
			if t.completeLocked() && !t.needsCheck {
				want = seeds < cfg.MaxActiveSeeds
				if want {
					seeds++
				}
			} else {
				want = downloads < cfg.MaxActiveDownloads
				if want {
					downloads++
				}
			}
		}
		t.queued = eligible && !want
		t.mu.Unlock()
		switch {
		case want && !running:
			toStart = append(toStart, t)
		case !want && running:
			toStop = append(toStop, t)
		}
	}
	for _, t := range toStop {
		e.stopTorrent(t, true)
	}
	for _, t := range toStart {
		e.startTorrent(t)
	}
}

// idleLast moves torrents that received nothing for a while behind the others, the one that was
// idle most recently last, so torrents without seeds take turns instead of holding every slot.
func idleLast(list []*torrent) []*torrent {
	idle := make(map[*torrent]time.Time, len(list))
	for _, t := range list {
		t.mu.Lock()
		idle[t] = t.idleAt
		t.mu.Unlock()
	}
	slices.SortStableFunc(list, func(a, b *torrent) int { return idle[a].Compare(idle[b]) })
	return list
}

func (e *Engine) restartTorrent(t *torrent) {
	e.schedMu.Lock()
	e.stopTorrent(t, false)
	e.schedMu.Unlock()
	e.reschedule()
}

func (e *Engine) startTorrent(t *torrent) {
	vpnOK, reason := e.vpnCheck(context.Background())
	if vpnOK {
		e.ensureListener()
	}
	t.mu.Lock()
	if t.running.Load() {
		t.mu.Unlock()
		return
	}
	if t.info == nil {
		if mi := e.loadInfo(t.hash); mi != nil {
			if err := t.setInfoLocked(mi); err == nil && t.store.AnyFileExists() {
				t.needsCheck = true
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.ctx, t.cancel = ctx, cancel
	t.vpnBlocked, t.vpnReason = !vpnOK, reason
	t.lastTick = time.Time{}
	t.metaSince = time.Time{}
	t.gainAt = time.Time{}
	t.running.Store(true)
	t.wg.Add(1)
	go t.writeLoop(ctx)
	if t.info != nil && t.needsCheck {
		t.checking = true
		t.wg.Add(1)
		go func() { defer t.wg.Done(); t.check(ctx) }()
	}
	t.wg.Add(1)
	go t.announceLoop(ctx)
	if t.stream != nil {
		t.wg.Add(1)
		go t.webSeedLoop(ctx)
	}
	t.mu.Unlock()
	e.ensureLoop()
}

// stopTorrent disconnects every peer and, when asked, tells the trackers the torrent stopped.
// It also ends a check of a torrent that is not running.
func (e *Engine) stopTorrent(t *torrent, announceStopped bool) {
	t.mu.Lock()
	if !t.running.Load() {
		t.mu.Unlock()
		e.cancelCheck(t)
		return
	}
	t.running.Store(false)
	cancel := t.cancel
	peers := make([]*peerConn, 0, len(t.peers))
	for p := range t.peers {
		peers = append(peers, p)
	}
	if t.stream != nil {
		t.stream.notifyLocked()
	}
	t.mu.Unlock()
	cancel()
	for _, p := range peers {
		p.close()
	}
	t.wg.Wait()
	t.mu.Lock()
	store := t.store
	t.partial = map[int]*partialPiece{}
	t.verifying = map[int]bool{}
	t.writeQ = nil
	t.dialing = 0
	if t.checking {
		t.checking = false
	}
	t.downRate, t.upRate = 0, 0
	t.mu.Unlock()
	if store != nil {
		store.Close()
	}
	if announceStopped {
		t.sendStopped(context.Background())
	}
	e.markDirty()
}

func (e *Engine) ensureLoop() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.loopActive || e.closed || !e.cfg.Enabled {
		return
	}
	e.loopActive = true
	stop := make(chan struct{})
	e.loopStop = stop
	e.loopWG.Add(1)
	go e.loop(stop)
}

func (e *Engine) loop(stop chan struct{}) {
	defer e.loopWG.Done()
	tick := time.NewTicker(e.opts.TickInterval)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
			if !e.maintain() {
				return
			}
		}
	}
}

// maintain is one engine tick. It returns false, closing the listener, once nothing is active.
func (e *Engine) maintain() bool {
	var running []*torrent
	for _, t := range e.ordered() {
		if t.running.Load() {
			running = append(running, t)
		}
	}
	if len(running) == 0 {
		e.mu.Lock()
		for _, t := range e.torrents {
			if t.running.Load() {
				e.mu.Unlock()
				return true
			}
		}
		e.loopActive = false
		e.mu.Unlock()
		e.closeListener()
		e.saveStateIfDirty(true)
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	ok, reason := e.vpnCheck(ctx)
	cancel()
	if ok {
		e.ensureListener()
	} else {
		e.closeListener()
	}
	cfg := e.Config()
	now := time.Now()
	var limitHit []*torrent
	idle := false
	for _, t := range running {
		if ok {
			e.unblockTorrent(t)
		} else {
			e.blockTorrent(t, reason)
		}
		if t.tick(now, cfg) {
			limitHit = append(limitHit, t)
		}
		t.mu.Lock()
		idle = idle || t.idleTurn
		t.idleTurn = false
		t.mu.Unlock()
	}
	if len(limitHit) > 0 {
		e.schedMu.Lock()
		for _, t := range limitHit {
			e.stopTorrent(t, true)
		}
		e.schedMu.Unlock()
		e.reschedule()
	} else if idle {
		// Telling trackers that a torrent stopped can take a while and must not delay the VPN check.
		e.loopWG.Add(1)
		go func() { defer e.loopWG.Done(); e.reschedule() }()
	}
	e.saveStateSoon()
	return true
}

// saveStateSoon runs the periodic save off the engine loop: flushing piece data can take
// seconds on a slow disk and must not delay the VPN check.
func (e *Engine) saveStateSoon() {
	if !e.dirty.Load() || !e.saving.CompareAndSwap(false, true) {
		return
	}
	e.loopWG.Add(1)
	go func() {
		defer e.loopWG.Done()
		defer e.saving.Store(false)
		e.saveStateIfDirty(false)
	}()
}

func (e *Engine) blockTorrent(t *torrent, reason string) {
	t.mu.Lock()
	t.vpnBlocked, t.vpnReason = true, reason
	if t.stream != nil {
		t.stream.notifyLocked()
	}
	peers := make([]*peerConn, 0, len(t.peers))
	for p := range t.peers {
		peers = append(peers, p)
	}
	t.mu.Unlock()
	for _, p := range peers {
		p.close()
	}
}

func (e *Engine) unblockTorrent(t *torrent) {
	t.mu.Lock()
	was := t.vpnBlocked
	t.vpnBlocked, t.vpnReason = false, ""
	t.mu.Unlock()
	if was {
		t.signal()
	}
}

func (e *Engine) vpnCheck(ctx context.Context) (bool, string) {
	if !e.Config().RequireVPN {
		return true, ""
	}
	e.vpnMu.Lock()
	fn := e.vpnFn
	if !e.vpnAt.IsZero() && time.Since(e.vpnAt) < vpnRecheckEvery {
		ok, reason := e.vpnOK, e.vpnReason
		e.vpnMu.Unlock()
		return ok, reason
	}
	e.vpnMu.Unlock()
	ok, reason := false, "no VPN connection check is available"
	if fn != nil {
		ok, reason = fn(ctx)
		if !ok && reason == "" {
			reason = "the VPN is not connected"
		}
	}
	e.vpnMu.Lock()
	e.vpnOK, e.vpnReason, e.vpnAt = ok, reason, time.Now()
	if ok {
		e.vpnReason = ""
	}
	e.vpnMu.Unlock()
	return ok, reason
}

// CheckVPN reports whether the VPN the engine needs is up right now (always true when none is required).
func (e *Engine) CheckVPN(ctx context.Context) (bool, string) {
	return e.vpnCheck(ctx)
}

func (e *Engine) vpnAllowed(ctx context.Context) bool {
	ok, _ := e.vpnCheck(ctx)
	return ok
}

func (e *Engine) vpnOKCached() bool {
	if !e.Config().RequireVPN {
		return true
	}
	e.vpnMu.Lock()
	defer e.vpnMu.Unlock()
	return e.vpnOK && time.Since(e.vpnAt) < vpnCacheFor
}

func (e *Engine) peerDialControl(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !PeerAddrAllowed(ap, e.opts.AllowLocal) {
		return errors.New("peer address is not allowed")
	}
	return nil
}

func (e *Engine) ensureListener() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.listener != nil || e.closed || !e.cfg.Enabled {
		return
	}
	if !e.listenFail.IsZero() && time.Since(e.listenFail) < 30*time.Second {
		return
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(e.opts.ListenHost, strconv.Itoa(e.cfg.ListenPort)))
	if err != nil {
		e.listenFail = time.Now()
		e.logWarn("built-in torrent engine could not open its peer port; only outgoing connections will be used",
			"port", e.cfg.ListenPort, "err", err)
		return
	}
	e.listenFail = time.Time{}
	e.listener = ln
	if ta, ok := ln.Addr().(*net.TCPAddr); ok {
		e.listenPort.Store(int32(ta.Port))
	}
	e.netWG.Add(1)
	go e.acceptLoop(ln)
}

func (e *Engine) closeListener() {
	e.mu.Lock()
	ln := e.listener
	e.listener = nil
	e.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
		e.listenPort.Store(0)
	}
}

func (e *Engine) acceptLoop(ln net.Listener) {
	defer e.netWG.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		host := shakeHost(conn.RemoteAddr())
		if !e.admitShake(host, conn) {
			_ = conn.Close()
			continue
		}
		e.netWG.Add(1)
		go func() {
			defer e.netWG.Done()
			defer e.releaseShake(host, conn)
			e.handleIncoming(conn)
		}()
	}
}

// shakeHost groups incoming connections by the machine behind them: an IPv4 address or an
// IPv6 /64.
func shakeHost(a net.Addr) netip.Prefix {
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return netip.Prefix{}
	}
	ip := ap.Addr().Unmap()
	bits := 32
	if ip.Is6() {
		bits = 64
	}
	p, _ := ip.Prefix(bits)
	return p
}

// admitShake takes a handshake slot unless all are busy or the host already holds its share.
func (e *Engine) admitShake(host netip.Prefix, conn net.Conn) bool {
	e.shakeMu.Lock()
	defer e.shakeMu.Unlock()
	if e.shakeStop || e.shakeHosts[host] >= maxShakesPerHost {
		return false
	}
	select {
	case e.shakes <- struct{}{}:
	default:
		return false
	}
	e.shakeHosts[host]++
	e.shakeConns[conn] = struct{}{}
	return true
}

func (e *Engine) releaseShake(host netip.Prefix, conn net.Conn) {
	e.shakeMu.Lock()
	defer e.shakeMu.Unlock()
	delete(e.shakeConns, conn)
	if e.shakeHosts[host]--; e.shakeHosts[host] <= 0 {
		delete(e.shakeHosts, host)
	}
	<-e.shakes
}

// stopShakes ends every incoming handshake still in progress and refuses new ones.
func (e *Engine) stopShakes() {
	e.shakeMu.Lock()
	defer e.shakeMu.Unlock()
	e.shakeStop = true
	for conn := range e.shakeConns {
		_ = conn.Close()
	}
}

func (e *Engine) handleIncoming(conn net.Conn) {
	ap, err := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err != nil || !e.vpnOKCached() || !PeerAddrAllowed(ap, e.opts.AllowLocal) {
		_ = conn.Close()
		return
	}
	if e.opts.IncomingAddrCheck != nil && e.Config().RequireVPN && !e.opts.AllowLocal {
		localAP, lerr := netip.ParseAddrPort(conn.LocalAddr().String())
		if lerr != nil || !e.opts.IncomingAddrCheck(localAP.Addr().Unmap()) {
			_ = conn.Close()
			return
		}
	}
	ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	h, err := readHandshake(conn)
	if err != nil {
		_ = conn.Close()
		return
	}
	t := e.lookup(h.InfoHash)
	if t == nil || !t.running.Load() {
		_ = conn.Close()
		return
	}
	if err := writeHandshake(conn, t.hash, e.peerID); err != nil {
		_ = conn.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})
	if !t.addPeer(conn, ap, h, false) {
		_ = conn.Close()
	}
}

// Shutdown stops every torrent (telling trackers), closes the listener and every peer
// connection, and saves the resume state.
func (e *Engine) Shutdown(ctx context.Context) error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	stop := e.loopStop
	if e.loopActive && stop != nil {
		close(stop)
	}
	e.loopActive = false
	e.mu.Unlock()
	e.closeListener()
	e.stopShakes()

	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for _, t := range e.ordered() {
			wg.Add(1)
			go func(t *torrent) {
				defer wg.Done()
				e.stopTorrent(t, true)
			}(t)
		}
		wg.Wait()
		e.loopWG.Wait()
		e.netWG.Wait()
		close(done)
	}()
	var err error
	select {
	case <-done:
	case <-ctx.Done():
		err = errors.New("built-in torrent engine did not stop in time")
	}
	for _, t := range e.ordered() {
		t.mu.Lock()
		if t.store != nil {
			t.store.Close()
		}
		t.mu.Unlock()
	}
	e.mu.Lock()
	loaded := e.loaded
	e.mu.Unlock()
	if loaded {
		// The last save flushes piece data; a save folder that hangs must not hang shutdown.
		saved := make(chan struct{})
		go func() { e.saveState(); close(saved) }()
		wait := time.NewTimer(finalSaveMax)
		defer wait.Stop()
		select {
		case <-saved:
		case <-wait.C:
			if err == nil {
				err = errors.New("built-in torrent engine could not save its state in time")
			}
		}
	}
	e.tracker.httpClient.CloseIdleConnections()
	return err
}

// ---- resume state ----

type savedTorrent struct {
	InfoHash    string   `json:"info_hash"`
	Name        string   `json:"name,omitempty"`
	Title       string   `json:"title,omitempty"`
	Category    string   `json:"category,omitempty"`
	Trackers    []string `json:"trackers,omitempty"`
	SaveDir     string   `json:"save_dir"`
	Have        string   `json:"have,omitempty"`
	Uploaded    int64    `json:"uploaded"`
	Downloaded  int64    `json:"downloaded"`
	AddedAt     int64    `json:"added_at"`
	CompletedAt int64    `json:"completed_at,omitempty"`
	SeedSeconds float64  `json:"seed_seconds"`
	Paused      bool     `json:"paused,omitempty"`
	Stopped     bool     `json:"stopped,omitempty"`
	Error       string   `json:"error,omitempty"`
	NeedsCheck  bool     `json:"needs_check,omitempty"`
	SeedRatio   *float64 `json:"seed_ratio,omitempty"`
	SeedMinutes *int     `json:"seed_minutes,omitempty"`
}

type savedState struct {
	Version  int            `json:"version"`
	Torrents []savedTorrent `json:"torrents"`
}

func (e *Engine) markDirty() { e.dirty.Store(true) }

func (e *Engine) metaDir() string {
	if e.opts.ConfigDir == "" {
		return ""
	}
	return filepath.Join(e.opts.ConfigDir, metaDirName)
}

func (e *Engine) saveInfo(hash InfoHash, info []byte) {
	dir := e.metaDir()
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		e.logWarn("could not save torrent metadata", "err", err)
		return
	}
	if err := writeFileAtomic(filepath.Join(dir, hash.Hex()+".info"), info); err != nil {
		e.logWarn("could not save torrent metadata", "err", err)
	}
}

func (e *Engine) loadInfo(hash InfoHash) *MetaInfo {
	dir := e.metaDir()
	if dir == "" {
		return nil
	}
	raw, err := readCapped(filepath.Join(dir, hash.Hex()+".info"), MaxTorrentFileBytes)
	if err != nil {
		return nil
	}
	mi, err := ParseInfoDict(raw)
	if err != nil || mi.InfoHash != hash {
		return nil
	}
	return mi
}

func readCapped(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("file too large")
	}
	return b, nil
}

func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

func (e *Engine) saveStateIfDirty(force bool) {
	if !e.dirty.Load() {
		return
	}
	e.saveMu.Lock()
	due := force || time.Since(e.lastSave) >= stateSaveEvery
	e.saveMu.Unlock()
	if due {
		e.saveState()
	}
}

func (e *Engine) saveState() {
	if e.opts.ConfigDir == "" {
		e.dirty.Store(false)
		return
	}
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	if !e.mayReplaceState() {
		return
	}
	e.dirty.Store(false)
	st := savedState{Version: 1, Torrents: []savedTorrent{}}
	var flush []*torrent
	for _, t := range e.ordered() {
		t.mu.Lock()
		s := savedTorrent{
			InfoHash: t.hash.Hex(), Name: t.name, Title: t.title, Category: t.category,
			Trackers: t.trackers, SaveDir: t.saveDir,
			Uploaded: t.uploaded.Load(), Downloaded: t.downloaded.Load(),
			AddedAt: t.addedAt.Unix(), SeedSeconds: t.seedSeconds,
			Paused: t.paused, Stopped: t.stopped, Error: t.errMsg,
			NeedsCheck: t.needsCheck && t.errMsg != "",
			SeedRatio:  t.seedRatio, SeedMinutes: t.seedMinutes,
		}
		if !t.completedAt.IsZero() {
			s.CompletedAt = t.completedAt.Unix()
		}
		var pending *torrent
		if t.info != nil && t.haveCount > 0 {
			s.Have = base64.StdEncoding.EncodeToString(t.have)
			if t.store != nil {
				pending = t
			}
		}
		t.mu.Unlock()
		st.Torrents = append(st.Torrents, s)
		flush = append(flush, pending)
	}
	// Piece data reaches the disk before the state that lists it. A torrent whose data cannot
	// be flushed is saved without its pieces and stops with an error, so it is checked again.
	for i, t := range flush {
		if t == nil {
			continue
		}
		t.mu.Lock()
		store := t.store
		t.mu.Unlock()
		if store == nil {
			continue
		}
		if err := store.Sync(); err != nil {
			st.Torrents[i].Have = ""
			st.Torrents[i].NeedsCheck = true
			t.mu.Lock()
			t.errMsg = "could not write to the save folder: " + cleanErr(err)
			t.needsCheck = true
			t.mu.Unlock()
			st.Torrents[i].Error = "could not write to the save folder: " + cleanErr(err)
			e.logWarn("torrent data could not be flushed to disk", "torrent", t.hash.Hex(), "err", err)
			go e.reschedule()
		}
	}
	data, err := json.Marshal(st)
	if err != nil {
		return
	}
	// A failed save stays pending and is retried at the normal save pace.
	e.lastSave = time.Now()
	if err := os.MkdirAll(e.opts.ConfigDir, 0o700); err != nil {
		e.logWarn("could not save torrent state", "err", err)
		e.dirty.Store(true)
		return
	}
	if err := writeFileAtomic(filepath.Join(e.opts.ConfigDir, stateFileName), data); err != nil {
		e.logWarn("could not save torrent state", "err", err)
		e.dirty.Store(true)
		return
	}
}

// mayReplaceState protects a saved list that is still loading or could not be loaded. An
// unreadable list stays in place while there is nothing to save, so the next start can try it
// again; otherwise it is kept under another name first. The caller holds saveMu.
func (e *Engine) mayReplaceState() bool {
	e.mu.Lock()
	loading, unread, empty := e.loading, e.unread, len(e.torrents) == 0
	e.mu.Unlock()
	if loading {
		e.dirty.Store(true)
		return false
	}
	if !unread {
		return true
	}
	if empty {
		e.dirty.Store(false)
		return false
	}
	path := filepath.Join(e.opts.ConfigDir, stateFileName)
	kept := path + ".bad-" + time.Now().UTC().Format("20060102-150405.000")
	if err := os.Rename(path, kept); err != nil && !errors.Is(err, os.ErrNotExist) {
		e.logWarn("could not set the unreadable torrent state aside; the new state is not saved", "err", err)
		e.lastSave = time.Now()
		e.dirty.Store(true)
		return false
	}
	e.logWarn("the unreadable torrent state was kept under another name", "file", kept)
	e.mu.Lock()
	e.unread = false
	e.mu.Unlock()
	return true
}

// loadState restores the saved list. It returns false when a list exists but cannot be read.
func (e *Engine) loadState() bool {
	if e.opts.ConfigDir == "" {
		return true
	}
	raw, err := readCapped(filepath.Join(e.opts.ConfigDir, stateFileName), maxStateFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return true
		}
		e.logWarn("could not read torrent state", "err", err)
		return false
	}
	var st savedState
	if err := json.Unmarshal(raw, &st); err != nil || st.Version != 1 {
		e.logWarn("torrent state file is not readable; starting with an empty list")
		return false
	}
	sort.SliceStable(st.Torrents, func(i, j int) bool { return st.Torrents[i].AddedAt < st.Torrents[j].AddedAt })
	for _, s := range st.Torrents {
		h, err := ParseInfoHash(s.InfoHash)
		if err != nil || strings.TrimSpace(s.SaveDir) == "" || !filepath.IsAbs(s.SaveDir) {
			continue
		}
		t := newTorrent(e, h)
		t.name, t.title, t.category = sanitizeText(s.Name), sanitizeText(s.Title), sanitizeText(s.Category)
		t.trackers = cleanTrackers(s.Trackers)
		t.saveDir = filepath.Clean(s.SaveDir)
		t.uploaded.Store(max(s.Uploaded, 0))
		t.downloaded.Store(max(s.Downloaded, 0))
		t.addedAt = time.Unix(s.AddedAt, 0)
		if s.CompletedAt > 0 {
			t.completedAt = time.Unix(s.CompletedAt, 0)
		}
		t.seedSeconds = max(s.SeedSeconds, 0)
		t.paused, t.stopped, t.errMsg = s.Paused, s.Stopped, s.Error
		t.seedRatio, t.seedMinutes = s.SeedRatio, s.SeedMinutes
		if mi := e.loadInfo(h); mi != nil {
			if err := t.setInfoLocked(mi); err != nil {
				t.errMsg = "could not prepare the save folder: " + cleanErr(err)
			} else if s.Have != "" {
				if bits, err := base64.StdEncoding.DecodeString(s.Have); err == nil && len(bits) == len(t.have) {
					n := mi.NumPieces()
					for i := 0; i < n; i++ {
						if bitset(bits).get(i) {
							t.have.set(i)
							t.haveCount++
							t.doneBytes += mi.PieceSize(i)
						}
					}
					if t.store.MissingFiles() {
						t.needsCheck = true
					}
				}
			}
			// A torrent that stopped on a write error is checked again before its pieces are trusted.
			if s.NeedsCheck && t.store != nil {
				t.needsCheck = true
			}
		}
		e.mu.Lock()
		if _, dup := e.torrents[h]; !dup && len(e.torrents) < maxTorrents {
			e.torrents[h] = t
			e.order = append(e.order, h)
		}
		e.mu.Unlock()
	}
	return true
}

// tokenBucket is a byte-rate limiter; a rate of 0 means unlimited.
type tokenBucket struct {
	mu     sync.Mutex
	rate   float64
	tokens float64
	last   time.Time
}

func (b *tokenBucket) SetRate(bytesPerSec int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rate = float64(max(bytesPerSec, 0))
	b.tokens = b.rate
	b.last = time.Now()
}

// Wait blocks until n bytes may pass.
func (b *tokenBucket) Wait(ctx context.Context, n int) error {
	b.mu.Lock()
	if b.rate <= 0 {
		b.mu.Unlock()
		return nil
	}
	now := time.Now()
	b.tokens = min(b.tokens+now.Sub(b.last).Seconds()*b.rate, b.rate)
	b.last = now
	b.tokens -= float64(n)
	var wait time.Duration
	if b.tokens < 0 {
		wait = time.Duration(-b.tokens / b.rate * float64(time.Second))
	}
	b.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

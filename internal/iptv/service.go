package iptv

import (
	"context"
	"crypto/cipher"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

// Size caps for fetched or uploaded sources.
const (
	MaxPlaylistBytes  int64 = 32 << 20  // 32 MiB
	MaxEPGUploadBytes int64 = 128 << 20 // 128 MiB cap for in-memory uploaded EPG files
	MaxEPGBytes       int64 = 1 << 30   // 1 GiB streaming cap (parsed token-by-token without buffering XML in RAM)
)

const (
	tsFormat  = "2006-01-02T15:04:05Z" // fixed-width UTC so TEXT comparisons order correctly
	maskToken = "••••••••"
	userAgent = "Vibarr-IPTV/1.0"
)

// Playlist refresh safety limits.
const (
	// A refresh that would drop more than half of a lineup of at least shrinkGuardMinChannels is
	// treated as a provider fault (short reply, outage page, expired login) unless the owner confirms it.
	shrinkGuardMinChannels = 20
	// Channels that vanish from the playlist but carry owner choices stay parked, out of sight, this long
	// so a favourite, hidden or kid-safe flag survives a provider hiccup.
	missingChannelGrace = 14 * 24 * time.Hour
)

// ShrinkError reports a playlist refresh that was not applied because it would remove most saved channels.
type ShrinkError struct {
	Saved, Received, WouldRemove int
}

func (e *ShrinkError) Error() string {
	return fmt.Sprintf("this refresh would remove %d of your %d channels (the provider sent %d), so nothing was changed; if the smaller list is correct, sync again and confirm",
		e.WouldRemove, e.Saved, e.Received)
}

var (
	ErrNotFound        = errors.New("not found")
	ErrSyncInProgress  = errors.New("a sync for this source is already running")
	errNoUsableSources = errors.New("source has no url or uploaded file")
)

// InputError marks caller mistakes (HTTP 400).
type InputError struct{ Msg string }

func (e *InputError) Error() string { return e.Msg }

func inputErr(format string, a ...any) error { return &InputError{Msg: fmt.Sprintf(format, a...)} }

// SyncError marks an upstream/parse failure while syncing (HTTP 502). Messages are already redacted.
type SyncError struct{ Msg string }

func (e *SyncError) Error() string { return e.Msg }

// ── Public models ────────────────────────────────────────────────────────────

type sourceView struct {
	ID               int64  `json:"id"`
	Name             string `json:"name"`
	SourceType       string `json:"source_type"` // url | upload
	RedactedURL      string `json:"redacted_url"`
	HasURL           bool   `json:"has_url"`
	HasFile          bool   `json:"has_file"`
	Enabled          bool   `json:"enabled"`
	AutoRefreshHours int    `json:"auto_refresh_hours"`
	LastSyncedAt     string `json:"last_synced_at"`
	LastError        string `json:"last_error"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at"`
}

// Playlist is an M3U source as returned over the API. The raw URL is write-only.
type Playlist struct {
	sourceView
	ChannelCount int `json:"channel_count"`
}

// EPGSource is an XMLTV source as returned over the API. The raw URL is write-only.
type EPGSource struct {
	sourceView
	ProgramCount int `json:"program_count"`
	// TimeOffsetMinutes moves every programme of this guide (for guides published in the wrong time zone).
	TimeOffsetMinutes int `json:"time_offset_minutes"`
}

// Program is one guide entry.
type Program struct {
	ChannelTvgID string `json:"channel_tvg_id"`
	ChannelName  string `json:"channel_name"`
	Title        string `json:"title"`
	Subtitle     string `json:"subtitle,omitempty"`
	Description  string `json:"description,omitempty"`
	Category     string `json:"category,omitempty"`
	Start        string `json:"start"`
	End          string `json:"end"`

	sourceID int64
	start    time.Time
	end      time.Time
}

// Channel is a playable live channel. The upstream stream URL is never serialized;
// RedactedURL is only populated for owners.
type Channel struct {
	ID          int64    `json:"id"`
	PlaylistID  int64    `json:"playlist_id"`
	TvgID       string   `json:"tvg_id"`
	Name        string   `json:"name"`
	Number      string   `json:"number"`
	GroupTitle  string   `json:"group_title"`
	LogoURL     string   `json:"logo_url"`
	Enabled     bool     `json:"enabled"`
	KidSafe     bool     `json:"kid_safe"`
	IsFavorite  bool     `json:"is_favorite"`
	SortOrder   int      `json:"sort_order"`
	UpdatedAt   string   `json:"updated_at"`
	StreamPath  string   `json:"stream_path"`
	RedactedURL string   `json:"redacted_url,omitempty"`
	OnNow       *Program `json:"on_now,omitempty"`
	UpNext      *Program `json:"up_next,omitempty"`

	streamURL  string
	guideShift time.Duration // from the playlist's tvg-shift
}

// GuideChannel is a channel plus its programs inside the guide window.
type GuideChannel struct {
	Channel
	Programs []Program `json:"programs"`
}

// Guide is the EPG grid for a time window.
type Guide struct {
	Start    string         `json:"start"`
	End      string         `json:"end"`
	Hours    int            `json:"hours"`
	Channels []GuideChannel `json:"channels"`
}

// SyncResult summarises one sync run.
type SyncResult struct {
	ID       int64  `json:"id"`
	Count    int    `json:"count"`
	Added    int    `json:"added"`
	Updated  int    `json:"updated"`
	Removed  int    `json:"removed"`
	Skipped  int    `json:"skipped"`
	SyncedAt string `json:"synced_at"`
	// Unchanged is set when the source is byte-identical to the last sync and nothing was rewritten.
	Unchanged bool `json:"unchanged,omitempty"`
}

// SourceInput creates a playlist or EPG source from a URL or uploaded content.
type SourceInput struct {
	Name             string `json:"name"`
	URL              string `json:"url"`
	Content          string `json:"content"`
	ContentEncoding  string `json:"content_encoding"` // "", "plain", "base64"
	Filename         string `json:"filename"`
	Enabled          *bool  `json:"enabled"`
	AutoRefreshHours *int   `json:"auto_refresh_hours"`
}

// SourcePatch updates a source. A blank (or still-masked) URL keeps the saved URL.
type SourcePatch struct {
	Name             *string `json:"name"`
	URL              *string `json:"url"`
	Content          *string `json:"content"`
	ContentEncoding  string  `json:"content_encoding"`
	Filename         string  `json:"filename"`
	Enabled          *bool   `json:"enabled"`
	AutoRefreshHours *int    `json:"auto_refresh_hours"`
	// TimeOffsetMinutes applies to guide sources only.
	TimeOffsetMinutes *int `json:"time_offset_minutes"`
}

// ChannelUpdate toggles per-channel visibility and the favorite star.
type ChannelUpdate struct {
	Enabled    *bool `json:"enabled"`
	KidSafe    *bool `json:"kid_safe"`
	IsFavorite *bool `json:"is_favorite"`
}

// ChannelFilter narrows ListChannels/ListGuide.
type ChannelFilter struct {
	Group           string
	Query           string
	PlaylistID      int64
	KidsOnly        bool // only kid_safe channels
	FavoritesOnly   bool // only starred channels
	IncludeDisabled bool // owner management view
	ShowSource      bool // include RedactedURL (owner only)
	Limit           int
	Offset          int
}

// StreamTarget is the resolved upstream for a stream request (server-side only).
type StreamTarget struct {
	ID              int64
	Name            string
	URL             string
	PublicOrigin    bool
	Logical         bool
	SourceChannelID int64
}

// ── Service ──────────────────────────────────────────────────────────────────

type sourceKind struct {
	table          string
	countCol       string
	filePrefix     string
	maxBytes       int64
	maxUploadBytes int64
	defaultRefresh int
}

var (
	playlistKind = sourceKind{table: "iptv_playlists", countCol: "channel_count", filePrefix: "playlist", maxBytes: MaxPlaylistBytes, maxUploadBytes: MaxPlaylistBytes, defaultRefresh: 24}
	epgKind      = sourceKind{table: "iptv_epg_sources", countCol: "program_count", filePrefix: "epg", maxBytes: MaxEPGBytes, maxUploadBytes: MaxEPGUploadBytes, defaultRefresh: 12}
)

type sourceRow struct {
	ID               int64
	Name             string
	SourceType       string
	URL              string
	FilePath         string
	Enabled          bool
	AutoRefreshHours int
	LastSyncedAt     string
	LastError        string
	Count            int
	CreatedAt        string
	UpdatedAt        string
}

func (r sourceRow) view() sourceView {
	v := sourceView{
		ID: r.ID, Name: r.Name, SourceType: r.SourceType,
		HasURL: r.URL != "", HasFile: r.FilePath != "",
		Enabled: r.Enabled, AutoRefreshHours: r.AutoRefreshHours,
		LastSyncedAt: r.LastSyncedAt, LastError: r.LastError,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
	if r.URL != "" {
		v.RedactedURL = RedactURL(r.URL)
	}
	return v
}

// Service manages IPTV playlists, guides and stream access.
type Service struct {
	db        *db.Manager
	configDir string

	fetchClient  *http.Client
	streamClient *http.Client
	logoClient   *http.Client

	// Now is the clock (overridable in tests).
	Now func() time.Time
	// FFmpegPath resolves the ffmpeg binary ("" = unavailable). Overridable in tests.
	FFmpegPath func() string

	lockMu    sync.Mutex
	syncLocks map[string]*sync.Mutex

	// RefreshGap is the pause between two sources during auto-refresh so one provider is not
	// hit by back-to-back downloads. Overridable in tests.
	RefreshGap time.Duration

	attemptMu    sync.Mutex
	lastAttempt  map[string]time.Time
	failures     map[string]int               // consecutive failed auto-refreshes per source
	fingerprints map[string]sourceFingerprint // last successfully synced playlist content per source

	segAEAD  cipher.AEAD
	remuxSem chan struct{}

	epgProgramCap int           // listings one guide may hold; 0 uses maxXMLTVPrograms
	streamStall   time.Duration // silence after which a relayed stream is ended; 0 uses streamStallTimeout
}

// NewService builds the IPTV service. Uploaded sources live in configDir/iptv/.
func NewService(dbm *db.Manager, configDir string) *Service {
	s := &Service{
		db:           dbm,
		configDir:    configDir,
		fetchClient:  newHTTPClient(5*time.Minute, 90*time.Second),
		streamClient: newHTTPClient(0, 20*time.Second),
		logoClient:   newHTTPClient(15*time.Second, 10*time.Second),
		Now:          time.Now,
		FFmpegPath:   defaultFFmpegPath,
		syncLocks:    map[string]*sync.Mutex{},
		RefreshGap:   5 * time.Second,
		lastAttempt:  map[string]time.Time{},
		failures:     map[string]int{},
		fingerprints: map[string]sourceFingerprint{},
		remuxSem:     make(chan struct{}, 4),
	}
	s.segAEAD = newSegmentAEAD()
	return s
}

var (
	iptvNAT64Prefix      = netip.MustParsePrefix("64:ff9b::/96")
	iptvNAT64LocalPrefix = netip.MustParsePrefix("64:ff9b:1::/48")
	iptv6to4Prefix       = netip.MustParsePrefix("2002::/16")
	iptvAWSIMDS6         = netip.MustParseAddr("fd00:ec2::254")
	iptvAzureWireV4      = netip.MustParseAddr("168.63.129.16")
	iptvAlibabaIMDSV4    = netip.MustParseAddr("100.100.100.200")
)

// CheckDialAddress blocks cloud metadata (169.254.0.0/16, 168.63.129.16, 100.100.100.200,
// fd00:ec2::254, NAT64-mapped), scoped IPv6, link-local (fe80::/10), multicast, and unspecified
// (0.0.0.0 / ::) targets after DNS resolution (defeating DNS rebinding). Loopback and RFC1918 LAN
// addresses remain allowed so local tuners and proxies (HDHomeRun, Dispatcharr, Threadfin, Docker)
// work cleanly.
func CheckDialAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return fmt.Errorf("invalid dial IP %q", host)
	}
	addr = addr.Unmap()
	if addr.Zone() != "" {
		return fmt.Errorf("iptv dial blocked for scoped IPv6 address %s", addr.String())
	}
	if iptvNAT64LocalPrefix.Contains(addr) {
		return fmt.Errorf("iptv dial blocked for local NAT64 address %s", addr.String())
	}
	if iptvNAT64Prefix.Contains(addr) {
		b := addr.As16()
		embedded := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		if embedded.IsLinkLocalUnicast() || embedded.IsLinkLocalMulticast() || embedded.IsMulticast() || embedded.IsUnspecified() || embedded == iptvAzureWireV4 || embedded == iptvAlibabaIMDSV4 {
			return fmt.Errorf("iptv dial blocked for NAT64 forbidden address %s (%s)", addr.String(), embedded.String())
		}
	}
	if iptv6to4Prefix.Contains(addr) {
		b := addr.As16()
		embedded := netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})
		if embedded.IsLinkLocalUnicast() || embedded.IsLinkLocalMulticast() || embedded.IsMulticast() || embedded.IsUnspecified() || embedded == iptvAzureWireV4 || embedded == iptvAlibabaIMDSV4 {
			return fmt.Errorf("iptv dial blocked for 6to4 forbidden address %s (%s)", addr.String(), embedded.String())
		}
	}
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return fmt.Errorf("iptv dial blocked for forbidden address %s", addr.String())
	}
	if addr == iptvAWSIMDS6 || addr == iptvAzureWireV4 || addr == iptvAlibabaIMDSV4 {
		return fmt.Errorf("iptv dial blocked for metadata address %s", addr.String())
	}
	return nil
}

// checkStreamHostAllowed validates a URL's target host IP(s) before passing it to an external
// process like ffmpeg that bypasses Go's net.Dialer.Control hook.
func checkStreamHostAllowed(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || checkScheme(u) != nil {
		return errors.New("invalid stream url")
	}
	host := strings.Trim(u.Hostname(), "[]")
	if addr, err := netip.ParseAddr(host); err == nil {
		return CheckDialAddress(addr.String())
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(lookupCtx, "ip", host)
	if err != nil {
		// Let ffmpeg report normal DNS failures; only block when resolution succeeds to a forbidden IP.
		return nil
	}
	for _, addr := range addrs {
		if err := CheckDialAddress(addr.String()); err != nil {
			return err
		}
	}
	return nil
}

func newHTTPClient(total, header time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
		ControlContext: func(ctx context.Context, network, address string, c syscall.RawConn) error {
			if err := CheckDialAddress(address); err != nil {
				return err
			}
			return guardDial(ctx, address)
		},
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialContext = dialer.DialContext
	tr.ResponseHeaderTimeout = header
	// A redirect address becomes part of every relative link in a playlist, so it must stay short.
	tr.MaxResponseHeaderBytes = 64 << 10
	return &http.Client{
		Timeout:   total,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if err := checkScheme(req.URL); err != nil {
				return err
			}
			return checkStreamTarget(req.Context(), req.URL)
		},
	}
}

func (s *Service) now() time.Time { return s.Now().UTC() }

func nowStamp(t time.Time) string { return t.UTC().Format(tsFormat) }

// playlistIsPublic reports whether playlistID is a URL-backed playlist whose origin is not
// exclusively on the local/private network. Channels from public playlists are never allowed
// to reach LAN or loopback hosts at play time (closing DNS-rebinding attacks).
// Once a URL-backed playlist is observed as public, is_public is latched to 1 in SQLite so
// subsequent DNS rebinding to a private IP cannot downgrade it to local/LAN access.
func (s *Service) playlistIsPublic(ctx context.Context, playlistID int64) bool {
	if s == nil || s.db == nil || s.db.Main == nil || playlistID <= 0 {
		return false
	}
	var srcType, rawURL string
	var isPublic int
	if err := s.db.Main.QueryRowContext(ctx,
		"SELECT source_type, url, is_public FROM iptv_playlists WHERE id = ?", playlistID,
	).Scan(&srcType, &rawURL, &isPublic); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false
		}
		return true
	}
	if srcType != "url" {
		return false
	}
	if isPublic != 0 {
		return true
	}
	storedURL := rawURL
	rawURL = strings.TrimSpace(s.db.MustDecryptSecret("iptv.source_url", rawURL))
	if rawURL == "" {
		// Fail closed: an unreadable URL-backed playlist must never grant LAN/loopback access.
		return true
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return true
	}
	pub, resolved := hostResolvedPublic(ctx, u.Hostname())
	if pub && resolved && ctx.Err() == nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = s.db.WriteMain(wctx, func(tx *sql.Tx) error {
			_, uerr := tx.ExecContext(wctx, "UPDATE iptv_playlists SET is_public = 1 WHERE id = ? AND source_type = 'url' AND url = ?", playlistID, storedURL)
			return uerr
		})
	}
	return pub
}

// IPTVDir is where uploaded playlist/guide files are stored.
func (s *Service) IPTVDir() string { return filepath.Join(s.configDir, "iptv") }

// ── Auto refresh ─────────────────────────────────────────────────────────────

// HasActiveSources reports whether IPTV is enabled in workspace settings and at least one
// playlist or XMLTV EPG source is enabled. When false, periodic IPTV maintenance stays completely idle.
func (s *Service) HasActiveSources(ctx context.Context) bool {
	if s == nil || s.db == nil || s.db.Main == nil {
		return false
	}
	if !s.db.GeneralBool(ctx, "module_iptv", true) {
		return false
	}
	var count int
	if err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT (SELECT COUNT(*) FROM iptv_playlists WHERE enabled = 1) + (SELECT COUNT(*) FROM iptv_epg_sources WHERE enabled = 1)",
	).Scan(&count); err != nil {
		return false
	}
	return count > 0
}

// SyncDue re-syncs enabled sources whose auto_refresh_hours have elapsed and prunes stale programs.
// Uploaded guides are re-read too so the [now-2h, now+48h] window keeps sliding.
func (s *Service) SyncDue(ctx context.Context) {
	if !s.HasActiveSources(ctx) {
		return
	}
	now := s.now()
	_ = s.db.WriteCache(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM iptv_epg_programs WHERE end_utc < ?`, nowStamp(now.Add(-GuidePast)))
		return err
	})
	type due struct {
		kind sourceKind
		id   int64
	}
	var list []due
	for _, kind := range []sourceKind{playlistKind, epgKind} {
		rows, err := s.listSources(ctx, kind)
		if err != nil {
			slog.Warn("iptv auto-refresh: list sources failed", "table", kind.table, "err", err)
			continue
		}
		for _, r := range rows {
			if !r.Enabled || r.AutoRefreshHours <= 0 {
				continue
			}
			if kind == playlistKind && r.SourceType != "url" {
				continue
			}
			last, perr := time.Parse(tsFormat, r.LastSyncedAt)
			if perr == nil && now.Sub(last) < time.Duration(r.AutoRefreshHours)*time.Hour {
				continue
			}
			key := kind.filePrefix + ":" + strconv.FormatInt(r.ID, 10)
			s.attemptMu.Lock()
			recent := now.Sub(s.lastAttempt[key]) < retryDelay(s.failures[key])
			if !recent {
				s.lastAttempt[key] = now
			}
			s.attemptMu.Unlock()
			if recent {
				continue
			}
			list = append(list, due{kind, r.ID})
		}
	}
	for i, d := range list {
		if i > 0 && s.RefreshGap > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(s.RefreshGap):
			}
		}
		if ctx.Err() != nil {
			return
		}
		var err error
		if d.kind == playlistKind {
			_, err = s.SyncPlaylist(ctx, d.id)
		} else {
			_, err = s.SyncEPG(ctx, d.id)
		}
		if errors.Is(err, ErrSyncInProgress) {
			continue
		}
		key := d.kind.filePrefix + ":" + strconv.FormatInt(d.id, 10)
		s.attemptMu.Lock()
		if err != nil {
			s.failures[key]++
		} else {
			delete(s.failures, key)
		}
		s.attemptMu.Unlock()
		if err != nil {
			s.forgetIfDeleted(ctx, d.kind, d.id)
			slog.Warn("iptv auto-refresh failed", "kind", d.kind.filePrefix, "id", d.id, "err", err)
		}
	}
}

// retryDelay is how long auto-refresh waits before trying a source again: one hour normally, doubling
// with each consecutive failure up to a day so a broken or rate-limiting provider is not hammered.
func retryDelay(failures int) time.Duration {
	d := time.Hour
	for i := 1; i < failures && d < 24*time.Hour; i++ {
		d *= 2
	}
	if d > 24*time.Hour {
		d = 24 * time.Hour
	}
	return d
}

// ── helpers ──────────────────────────────────────────────────────────────────

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	// Cut on a rune boundary.
	for n > 0 && !utf8RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

package downloads

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/nntp"
)

// MalwareExtensions blocked automatically during download/import hygiene checks.
var BlockedExtensions = map[string]bool{
	".exe": true, ".lnk": true, ".scr": true, ".bat": true,
	".cmd": true, ".vbs": true, ".vbe": true, ".js": true,
	".jse": true, ".msi": true, ".pif": true, ".com": true,
	".jar": true, ".wsf": true, ".hta": true, ".ps1": true,
	".reg": true, ".zipx": true,
}

// ValidTransitions defines the durable import state machine:
// grabbed -> downloading -> completed -> stable -> unpacked -> imported (or failed/blocked)
var ValidTransitions = map[string][]string{
	"grabbed":     {"downloading", "failed", "blocked"},
	"downloading": {"completed", "failed", "blocked"},
	"completed":   {"stable", "failed", "blocked"},
	"stable":      {"unpacked", "imported", "failed", "blocked"},
	"unpacked":    {"imported", "failed", "blocked"},
}

type ClientConfig struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"` // vibarr_usenet | vibarr_torrent
	BaseURL   string `json:"base_url"`
	Username  string `json:"username"`
	HasSecret bool   `json:"has_secret"`
	Category  string `json:"category"`
	Enabled   bool   `json:"enabled"`
	// Routing: Priority is the level (1 is tried first; clients on the same level share downloads
	// in ratio mode by Weight). ProviderRole applies to built-in Usenet providers only.
	Protocol     string `json:"protocol"`
	Priority     int    `json:"priority"`
	Weight       int    `json:"weight"`
	ProviderRole string `json:"provider_role"`
	MaxActive    int    `json:"max_active"`
	MinSizeGB    int    `json:"min_size_gb"`
	MaxSizeGB    int    `json:"max_size_gb"`
	// Retired marks a client kind from an older version that Vibarr no longer sends downloads to.
	Retired bool `json:"retired,omitempty"`
}

func (c *ClientConfig) setRouting(r clientRouting) {
	c.Protocol = ProtocolForKind(c.Kind)
	c.Priority, c.Weight = r.Priority, r.weight()
	c.ProviderRole = firstNonEmpty(r.Role, ProviderRolePrimary)
	c.MaxActive, c.MinSizeGB, c.MaxSizeGB = r.MaxActive, r.MinSizeGB, r.MaxSizeGB
}

// MarshalJSON never serializes credentials embedded in a stored base_url.
func (c ClientConfig) MarshalJSON() ([]byte, error) {
	type plain ClientConfig
	out := plain(c)
	out.BaseURL = displayClientURL(out.BaseURL)
	return json.Marshal(out)
}

type AddClientInput struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	BaseURL   string `json:"base_url"`
	Username  string `json:"username"`
	Secret    string `json:"secret"`
	APISecret string `json:"api_secret"`
	Category  string `json:"category"`
}

type DownloadItem struct {
	ID             int64   `json:"id"`
	TitleID        *int64  `json:"title_id,omitempty"`
	SlotID         int64   `json:"slot_id,omitempty"`
	EpisodeID      int64   `json:"episode_id,omitempty"`
	IndexerID      int64   `json:"indexer_id,omitempty"`
	ClientID       *int64  `json:"client_id"`
	ClientName     string  `json:"client_name"`
	ExternalID     string  `json:"external_id"`
	Dispatched     bool    `json:"dispatched"`
	ReleaseTitle   string  `json:"release_title"`
	Protocol       string  `json:"protocol"`
	State          string  `json:"state"`
	ProgressPct    float64 `json:"progress_pct"`
	StagingPath    string  `json:"staging_path"`
	FinalPath      string  `json:"final_path"`
	RootID         string  `json:"root_id,omitempty"`
	RootUnresolved bool    `json:"root_unresolved,omitempty"`
	LastError      string  `json:"last_error"`
	UpdatedAt      string  `json:"updated_at"`
}

// DownloadTarget binds a grab to a specific title and optional movie slot or TV episode.
type DownloadTarget struct {
	TitleID   *int64
	SlotID    int64
	EpisodeID int64
}

type PushAttempt struct {
	ClientID   int64  `json:"client_id"`
	ClientName string `json:"client_name"`
	OK         bool   `json:"ok"`
	Detail     string `json:"detail"`
}

type Dispatch struct {
	Dispatched bool          `json:"dispatched"`
	ClientID   int64         `json:"client_id,omitempty"`
	ClientName string        `json:"client_name,omitempty"`
	ClientKind string        `json:"client_kind,omitempty"`
	ExternalID string        `json:"external_id,omitempty"`
	Reason     string        `json:"reason,omitempty"` // "" | "no_client" | "hygiene_blocked"
	Attempts   []PushAttempt `json:"attempts,omitempty"`
}

// ErrClientPushFailed is returned (wrapped in PushError) when every enabled matching download client rejected a grab.
var ErrClientPushFailed = errors.New("every enabled download client rejected the release")

type PushError struct {
	Protocol string
	Attempts []PushAttempt
}

// Error is one plain sentence naming every client and why it could not take the release.
func (e *PushError) Error() string {
	return pushFailureSentence(e.Attempts)
}

func (e *PushError) Unwrap() error { return ErrClientPushFailed }

// GrabInput is the unified end-to-end grab request (link is never logged, stored, or echoed).
type GrabInput struct {
	Target         DownloadTarget
	ReleaseTitle   string
	Link           string
	Protocol       string
	SizeBytes      int64
	IndexerID      int64
	IndexerBaseURL string
}

// EventPublisher allows downloads.Service to publish download.push_failed audit events without tight coupling.
type EventPublisher interface {
	Publish(ctx context.Context, eventType string, data map[string]any, entityKind, entityID string) (events.Event, error)
}

// ProtocolForKind maps a download client kind to its normalized protocol ("usenet" or "torrent").
func ProtocolForKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case ClientKindVibarrUsenet:
		return "usenet"
	case ClientKindVibarrTorrent:
		return "torrent"
	default:
		return ""
	}
}

// ErrReleaseBlocklisted is returned when a release matches release_blocklist.
var ErrReleaseBlocklisted = errors.New("release is blocklisted")

// ErrDuplicateDownload is returned (wrapped in DuplicateError) when the same release is already active in the queue.
var ErrDuplicateDownload = errors.New("release is already active in the download queue")

// DuplicateError carries the active download ID while matching errors.Is(..., ErrDuplicateDownload).
type DuplicateError struct {
	ExistingID int64
	State      string
}

func (e *DuplicateError) Error() string {
	return fmt.Sprintf("release is already active in the download queue (download #%d, state: %s)", e.ExistingID, e.State)
}

func (e *DuplicateError) Unwrap() error { return ErrDuplicateDownload }

// ErrTorrentBlocked is returned (wrapped in GateError) when the VPN Kill-Switch blocks a torrent grab.
var ErrTorrentBlocked = errors.New("torrent download blocked by VPN kill switch")

// GateError carries structured VPN kill-switch denial details while matching errors.Is(..., ErrTorrentBlocked).
type GateError struct {
	Status string
	Reason string
}

func (e *GateError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("VPN kill switch (%s): %s", e.Status, e.Reason)
	}
	return ErrTorrentBlocked.Error()
}

func (e *GateError) Unwrap() error { return ErrTorrentBlocked }

// TorrentGate enforces outbound VPN health before any torrent download is accepted.
type TorrentGate interface {
	CheckTorrent(ctx context.Context, source, release string) error
}

type grabSourceKey struct{}

// WithGrabSource tags a context with the caller origin (e.g. "api", "sports") for kill-switch audit events.
func WithGrabSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, grabSourceKey{}, source)
}

func grabSourceFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(grabSourceKey{}).(string); ok && v != "" {
		return v
	}
	return "api"
}

// NormalizeProtocol maps aliases (torznab/magnet -> torrent, newznab/nzb/"" -> usenet) and rejects unknown protocols.
func NormalizeProtocol(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "usenet", "newznab", "nzb":
		return "usenet", nil
	case "torrent", "torznab", "magnet":
		return "torrent", nil
	default:
		return "", fmt.Errorf("unsupported protocol %q (must be usenet or torrent)", strings.TrimSpace(raw))
	}
}

type Service struct {
	db             *db.Manager
	gateMu         sync.RWMutex
	torrentGate    TorrentGate
	protocolPolicy func(ctx context.Context, proto string) error
	events         EventPublisher
	nowFn          func() time.Time
	inFlightMu     sync.Mutex
	inFlight       map[string]struct{}
	native         *nativeUsenetEngine
	bt             builtInTorrent
	liveView       liveViewCache
	health         clientHealth
	runtimeDownBps atomic.Int64
	runtimeUpBps   atomic.Int64
	cinema         *CinemaPriorityController
}

func NewService(dbm *db.Manager) *Service {
	s := &Service{db: dbm, inFlight: map[string]struct{}{}}
	s.native = newNativeUsenetEngine(s)
	s.cinema = NewCinemaPriorityController(s, dbm)
	_ = s.ensureClientPriorities(context.Background())
	s.reconcilePendingDispatchOnStart()
	s.settleUnsupportedClientsOnStart()
	s.releaseClientlessGrabsOnStart()
	return s
}

// Close shuts down background native Usenet workers and idle NNTP pools cleanly.
func (s *Service) Close() {
	_ = s.CloseWithTimeout(20 * time.Second)
}

// CloseWithTimeout shuts down background native Usenet workers and completion hooks within d,
// returning true only if every worker loop and completion hook exited before timeout.
func (s *Service) CloseWithTimeout(d time.Duration) bool {
	if s == nil {
		return true
	}
	start := time.Now()
	ok := true
	if s.native != nil {
		ok = s.native.CloseWithTimeout(d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), max(d-time.Since(start), time.Millisecond))
	defer cancel()
	if err := s.ShutdownBuiltInTorrent(ctx); err != nil {
		ok = false
	}
	s.SetOnSwappedTargets(nil)
	return ok
}

// RestoreNativeQueue loads any persisted unfinished Built-In Usenet jobs from Staging on boot.
func (s *Service) RestoreNativeQueue(ctx context.Context) {
	if s != nil && s.native != nil {
		s.native.Restore(ctx)
	}
}

// SetNativeStagingDir overrides the Staging folder used by Vibarr's Built-In Usenet downloader (for tests).
func (s *Service) SetNativeStagingDir(dir string) {
	if s != nil && s.native != nil {
		s.native.SetStagingDir(dir)
	}
}

// SetNativeAllowLoopbackForTest permits loopback NNTP test servers in unit/integration tests.
func (s *Service) SetNativeAllowLoopbackForTest(allow bool) {
	if s != nil && s.native != nil {
		s.native.SetAllowLoopbackForTest(allow)
	}
}

// SetClockForTest overrides the clock used by Queue Guard strike spacing and pruning in unit tests.
func (s *Service) SetClockForTest(fn func() time.Time) {
	s.gateMu.Lock()
	s.nowFn = fn
	s.gateMu.Unlock()
}

func (s *Service) nowUTC() time.Time {
	s.gateMu.RLock()
	fn := s.nowFn
	s.gateMu.RUnlock()
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) acquireInFlight(releaseTitle string) (func(), bool) {
	key := strings.ToLower(strings.TrimSpace(releaseTitle))
	s.inFlightMu.Lock()
	if s.inFlight == nil {
		s.inFlight = map[string]struct{}{}
	}
	if _, exists := s.inFlight[key]; exists {
		s.inFlightMu.Unlock()
		return nil, false
	}
	s.inFlight[key] = struct{}{}
	s.inFlightMu.Unlock()
	return func() {
		s.inFlightMu.Lock()
		delete(s.inFlight, key)
		s.inFlightMu.Unlock()
	}, true
}

// ActiveDownloadStatesSQL lists the SQL state literals that represent an in-flight or uncertain
// download so duplicate-grab, hunt, and pruning checks stay consistent across packages.
const ActiveDownloadStatesSQL = "'pending_dispatch','dispatch_unknown','grabbed','downloading','completed','stable','unpacked'"

func (s *Service) findActiveDuplicate(ctx context.Context, releaseTitle string, dispatchedOnly bool) (int64, string, bool) {
	q := "SELECT id, state FROM downloads WHERE lower(trim(release_title)) = lower(trim(?)) " +
		"AND state IN (" + ActiveDownloadStatesSQL + ")"
	if dispatchedOnly {
		q += " AND (dispatched = 1 OR state IN ('pending_dispatch', 'dispatch_unknown'))"
	}
	q += " ORDER BY id DESC LIMIT 1"
	var id int64
	var state string
	if err := s.db.ReadMain().QueryRowContext(ctx, q, releaseTitle).Scan(&id, &state); err == nil && id > 0 {
		return id, state, true
	}
	return 0, "", false
}

func (s *Service) SetEvents(p EventPublisher) {
	s.gateMu.Lock()
	s.events = p
	s.gateMu.Unlock()
}

func (s *Service) SetTorrentGate(g TorrentGate) {
	s.gateMu.Lock()
	s.torrentGate = g
	s.gateMu.Unlock()
}

// SetProtocolPolicy injects a Workspace Profile protocol gate (e.g. blocking torrents when download_mode="usenet").
// A nil policy allows all protocols so isolated unit tests remain unaffected.
func (s *Service) SetProtocolPolicy(fn func(ctx context.Context, proto string) error) {
	s.gateMu.Lock()
	s.protocolPolicy = fn
	s.gateMu.Unlock()
}

// ProtocolAllowed reports whether the active Workspace Profile allows the given protocol. An explicitly
// saved download_mode / stack_mode is always enforced here (so Grab rejects torrents in Usenet Only
// and NZBs in Torrents Only), then any injected policy (which also covers inferred defaults) runs.
func (s *Service) ProtocolAllowed(ctx context.Context, proto string) error {
	if err := s.savedWorkspaceDenies(ctx, proto); err != nil {
		return err
	}
	s.gateMu.RLock()
	fn := s.protocolPolicy
	s.gateMu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn(ctx, proto)
}

// TorrentGateOK runs a single VPN kill-switch preflight probe (used once per scheduled auto-hunt run).
func (s *Service) TorrentGateOK(ctx context.Context, source string) (bool, string) {
	s.gateMu.RLock()
	gate := s.torrentGate
	s.gateMu.RUnlock()
	if gate == nil {
		return true, ""
	}
	if err := gate.CheckTorrent(ctx, source, "preflight"); err != nil {
		return false, RedactError(err)
	}
	return true, ""
}

// HasClientFor reports whether at least one enabled download client exists for the given protocol.
func (s *Service) HasClientFor(ctx context.Context, protocol string) (bool, error) {
	norm, err := NormalizeProtocol(protocol)
	if err != nil {
		return false, err
	}
	clients, err := s.enabledForProtocol(ctx, norm)
	if err != nil {
		return false, err
	}
	return len(clients) > 0, nil
}

// enabledForProtocol returns the clients that may be handed a download of the protocol, in
// routing order.
func (s *Service) enabledForProtocol(ctx context.Context, protocol string) ([]clientCreds, error) {
	if err := s.ensureClientPriorities(ctx); err != nil {
		return nil, err
	}
	all, err := s.listCreds(ctx)
	if err != nil {
		return nil, err
	}
	return routableClients(all, protocol), nil
}

func IsMalwareFilename(filename string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	return BlockedExtensions[ext]
}

func (s *Service) ListClients(ctx context.Context) ([]ClientConfig, error) {
	if err := s.ensureClientPriorities(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.ReadMain().QueryContext(
		ctx,
		"SELECT id, name, kind, base_url, username, secret, category, enabled, "+clientRoutingColumns+" FROM download_clients ORDER BY id ASC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []ClientConfig{}
	for rows.Next() {
		var c ClientConfig
		var sec string
		var en int
		var routing clientRouting
		if err := rows.Scan(append([]any{&c.ID, &c.Name, &c.Kind, &c.BaseURL, &c.Username, &sec, &c.Category, &en}, routing.scanDest()...)...); err != nil {
			return nil, err
		}
		c.HasSecret = sec != ""
		c.Enabled = en != 0
		c.Retired = !IsSupportedClientKind(c.Kind)
		c.setRouting(routing)
		out = append(out, c)
	}
	return out, rows.Err()
}

type PatchClientInput struct {
	Name      *string `json:"name,omitempty"`
	Kind      *string `json:"kind,omitempty"`
	BaseURL   *string `json:"base_url,omitempty"`
	Username  *string `json:"username,omitempty"`
	Secret    *string `json:"secret,omitempty"`
	APISecret *string `json:"api_secret,omitempty"`
	Category  *string `json:"category,omitempty"`
	Enabled   *bool   `json:"enabled,omitempty"`
	// Routing fields; see ClientConfig.
	Priority     *int    `json:"priority,omitempty"`
	Weight       *int    `json:"weight,omitempty"`
	ProviderRole *string `json:"provider_role,omitempty"`
	MaxActive    *int    `json:"max_active,omitempty"`
	MinSizeGB    *int    `json:"min_size_gb,omitempty"`
	MaxSizeGB    *int    `json:"max_size_gb,omitempty"`
}

// NormalizeClientURL returns the canonical base_url for a built-in downloader: the fixed address of
// the built-in torrent engine, or a normalized nntp(s):// provider address.
func NormalizeClientURL(kind, raw string) string {
	clean := strings.TrimSpace(raw)
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case ClientKindVibarrTorrent:
		return builtInTorrentURL
	case ClientKindVibarrUsenet:
		if norm, err := nntp.NormalizeServerURL(clean); err == nil {
			return norm
		}
	}
	return clean
}

// validateClientURL checks a normalized built-in downloader base_url.
func validateClientURL(kind, baseURL string) error {
	switch kind {
	case ClientKindVibarrUsenet:
		_, err := nntp.ParseServerURL(baseURL)
		return err
	case ClientKindVibarrTorrent:
		if baseURL != builtInTorrentURL {
			return errors.New("base_url of the built-in torrent client must be " + builtInTorrentURL)
		}
		return nil
	}
	return ErrUnsupportedClientKind
}

// displayClientURL returns a client URL without any embedded credentials, for API responses and
// error messages.
func displayClientURL(baseURL string) string {
	u, err := url.Parse(baseURL)
	if err != nil || u.User == nil {
		return baseURL
	}
	u.User = nil
	return u.String()
}

func (s *Service) AddClient(ctx context.Context, in AddClientInput) (ClientConfig, error) {
	name := strings.TrimSpace(in.Name)
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	baseURL := NormalizeClientURL(kind, in.BaseURL)
	if !IsSupportedClientKind(kind) {
		return ClientConfig{}, ErrUnsupportedClientKind
	}
	if kind == ClientKindVibarrTorrent && s.hasBuiltInTorrentClient(ctx, 0) {
		return ClientConfig{}, ErrBuiltInTorrentClientExists
	}
	if name == "" || baseURL == "" {
		return ClientConfig{}, errors.New("name and base_url are required")
	}
	if err := validateClientURL(kind, baseURL); err != nil {
		return ClientConfig{}, err
	}
	cat := strings.TrimSpace(in.Category)
	if cat == "" {
		cat = "vibarr"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)

	sec := strings.TrimSpace(in.Secret)
	if sec == "" {
		sec = strings.TrimSpace(in.APISecret)
	}
	if err := s.ensureClientPriorities(ctx); err != nil {
		return ClientConfig{}, err
	}
	var id int64
	routing := clientRouting{Weight: 1, Role: ProviderRolePrimary}
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(
			ctx,
			"INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, created_at, updated_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?) RETURNING id",
			name, kind, baseURL, strings.TrimSpace(in.Username), s.db.EncryptSecret("download_clients.secret", sec), cat, now, now,
		).Scan(&id); err != nil {
			return err
		}
		level, err := placeNewClientTx(ctx, tx, id, kind)
		routing.Priority = level
		if err != nil {
			return err
		}
		return releaseClientlessGrabsTx(ctx, tx, ProtocolForKind(kind), now)
	})
	if err != nil {
		return ClientConfig{}, err
	}
	out := ClientConfig{
		ID:        id,
		Name:      name,
		Kind:      kind,
		BaseURL:   baseURL,
		Username:  strings.TrimSpace(in.Username),
		HasSecret: sec != "",
		Category:  cat,
		Enabled:   true,
	}
	out.setRouting(routing)
	return out, nil
}

// clientEndpointRequiresSecretClear reports whether switching a client's endpoint or kind must drop
// its saved secret unless replaced: any kind change, host change or TLS downgrade. Usenet alternate
// TLS ports on the same host stay valid.
func clientEndpointRequiresSecretClear(curKind, nextKind, curURL, nextURL string) bool {
	if curKind != nextKind {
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
	return strings.EqualFold(u1.Scheme, "nntps") && !strings.EqualFold(u2.Scheme, "nntps")
}

// PatchClient updates an existing download client. Leaving secret/api_secret blank preserves the stored secret.
func (s *Service) PatchClient(ctx context.Context, id int64, in PatchClientInput) (ClientConfig, error) {
	if err := s.ensureClientPriorities(ctx); err != nil {
		return ClientConfig{}, err
	}
	cur, err := s.getCreds(ctx, id)
	if err != nil {
		return ClientConfig{}, err
	}
	name := cur.Name
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
		if name == "" {
			return ClientConfig{}, errors.New("name cannot be empty")
		}
	}
	kind := cur.Kind
	if in.Kind != nil {
		k := strings.ToLower(strings.TrimSpace(*in.Kind))
		if !IsSupportedClientKind(k) {
			return ClientConfig{}, ErrUnsupportedClientKind
		}
		kind = k
		if kind == ClientKindVibarrTorrent && cur.Kind != ClientKindVibarrTorrent && s.hasBuiltInTorrentClient(ctx, id) {
			return ClientConfig{}, ErrBuiltInTorrentClientExists
		}
	}
	baseURL := cur.BaseURL
	if cur.Kind == ClientKindVibarrTorrent && kind != ClientKindVibarrTorrent && in.BaseURL == nil {
		return ClientConfig{}, errors.New("base_url is required when changing the kind of the built-in torrent client")
	}
	if kind == ClientKindVibarrTorrent {
		baseURL = builtInTorrentURL
	} else if in.BaseURL != nil {
		b := NormalizeClientURL(kind, *in.BaseURL)
		if uerr := validateClientURL(kind, b); uerr != nil {
			return ClientConfig{}, uerr
		}
		baseURL = b
	}
	username := cur.Username
	if in.Username != nil {
		username = strings.TrimSpace(*in.Username)
	}
	sec := cur.Secret
	secReplaced := false
	if in.Secret != nil && strings.TrimSpace(*in.Secret) != "" {
		sec = strings.TrimSpace(*in.Secret)
		secReplaced = true
	} else if in.APISecret != nil && strings.TrimSpace(*in.APISecret) != "" {
		sec = strings.TrimSpace(*in.APISecret)
		secReplaced = true
	}
	// Never carry a saved client secret across host, kind, HTTP port, or TLS-downgrade changes without replacement.
	clearSecret := false
	if (in.BaseURL != nil || in.Kind != nil) && !secReplaced && clientEndpointRequiresSecretClear(cur.Kind, kind, cur.BaseURL, baseURL) {
		sec = ""
		clearSecret = true
	}
	cat := cur.Category
	if in.Category != nil {
		cat = strings.TrimSpace(*in.Category)
		if cat == "" {
			cat = "vibarr"
		}
	}
	enabled := cur.Enabled
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	enInt := 0
	if enabled {
		enInt = 1
	}
	routing, err := validateRoutingPatch(kind, cur.Routing, in)
	if err != nil {
		return ClientConfig{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	// An unchanged secret on the same host keeps its stored value as is, so a secret the vault cannot read is never
	// replaced by an empty one just because another field was edited.
	var encSecret any
	if clearSecret {
		encSecret = ""
	} else if sec != cur.Secret {
		encSecret = s.db.EncryptSecret("download_clients.secret", sec)
	}
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, e := tx.ExecContext(
			ctx,
			"UPDATE download_clients SET name = ?, kind = ?, base_url = ?, username = ?, secret = COALESCE(?, secret), category = ?, enabled = ?, updated_at = ? WHERE id = ?",
			name, kind, baseURL, username, encSecret, cat, enInt, now, id,
		); e != nil {
			return e
		}
		if e := saveRoutingPatchTx(ctx, tx, id, cur.Routing, routing, ProtocolForKind(cur.Kind), ProtocolForKind(kind)); e != nil {
			return e
		}
		if enabled && (!cur.Enabled || kind != cur.Kind) {
			if e := releaseClientlessGrabsTx(ctx, tx, ProtocolForKind(kind), now); e != nil {
				return e
			}
		}
		if in.Priority != nil {
			return nil
		}
		return tx.QueryRowContext(ctx, "SELECT priority FROM download_clients WHERE id = ?", id).Scan(&routing.Priority)
	})
	if err != nil {
		return ClientConfig{}, err
	}
	s.health.markUp(id)
	out := ClientConfig{
		ID:        id,
		Name:      name,
		Kind:      kind,
		BaseURL:   baseURL,
		Username:  username,
		HasSecret: sec != "",
		Category:  cat,
		Enabled:   enabled,
	}
	out.setRouting(routing)
	return out, nil
}

func (s *Service) DeleteClient(ctx context.Context, id int64) error {
	var kind string
	var activeExtIDs []string
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		rows, qerr := tx.QueryContext(ctx,
			"SELECT external_id FROM downloads WHERE client_id = ? AND external_id != '' AND state NOT IN ('imported', 'failed', 'blocked')",
			id,
		)
		if qerr == nil {
			for rows.Next() {
				var eid string
				if rows.Scan(&eid) == nil && strings.TrimSpace(eid) != "" {
					activeExtIDs = append(activeExtIDs, strings.TrimSpace(eid))
				}
			}
			_ = rows.Close()
		}
		failActiveDownloadsOfClientTx(ctx, tx, id, "Download client was removed before this download finished", s.nowUTC().Format(time.RFC3339Nano))
		if err := tx.QueryRowContext(ctx, "DELETE FROM download_clients WHERE id = ? RETURNING kind", id).Scan(&kind); err != nil {
			return err
		}
		return resetRotationTx(ctx, tx, ProtocolForKind(kind))
	})
	if err != nil {
		return err
	}
	s.health.markUp(id)
	// Stop any active engine jobs owned by the deleted client so they don't keep running unseen.
	for _, extID := range activeExtIDs {
		switch kind {
		case ClientKindVibarrUsenet:
			if s.native != nil {
				_ = s.native.Remove(extID, false)
			}
		case ClientKindVibarrTorrent:
			if eng := s.BuiltInTorrent(ctx); eng != nil {
				_ = eng.Remove(extID, false)
			}
		}
	}
	s.invalidateLiveView()
	return nil
}

func (s *Service) CreateDownload(ctx context.Context, releaseTitle, protocol string) (DownloadItem, error) {
	return s.CreateDownloadForTitle(ctx, nil, releaseTitle, protocol)
}

func (s *Service) CreateDownloadForTitle(ctx context.Context, titleID *int64, releaseTitle, protocol string) (DownloadItem, error) {
	return s.CreateDownloadForTarget(ctx, DownloadTarget{TitleID: titleID}, releaseTitle, protocol)
}

// Grab validates link/protocol, enforces the VPN kill-switch and malware hygiene guard,
// hands the release to one enabled client of the protocol, chosen by the routing levels and the
// protocol's routing mode, and persists the resulting downloads row. When the chosen client cannot
// take the release for a reason of its own (unreachable, refusing adds, full), the next client is
// tried; a release no client would take is not offered around, and a client that was sent the
// release but never answered ends the grab, so one release never ends up on two clients. If enabled
// clients exist and none accepts, returns *PushError and writes NO downloads row so the caller can
// retry with the same candidate.
func (s *Service) Grab(ctx context.Context, in GrabInput) (DownloadItem, Dispatch, error) {
	releaseTitle := strings.TrimSpace(in.ReleaseTitle)
	if releaseTitle == "" {
		return DownloadItem{}, Dispatch{}, errors.New("release_title is required")
	}
	normProto, err := NormalizeProtocol(in.Protocol)
	if err != nil {
		return DownloadItem{}, Dispatch{}, err
	}
	if err := s.ProtocolAllowed(ctx, normProto); err != nil {
		return DownloadItem{}, Dispatch{}, err
	}
	if err := ValidateReleaseLink(normProto, in.Link); err != nil {
		return DownloadItem{}, Dispatch{}, err
	}
	// 1. Blocklist check (cheap local read, before VPN probe or client push).
	if blocked, berr := s.IsReleaseBlocklisted(ctx, releaseTitle); berr == nil && blocked {
		return DownloadItem{}, Dispatch{}, ErrReleaseBlocklisted
	}
	// 2. Active duplicate check + in-flight mutex to prevent concurrent double-pushes.
	releaseFlight, ok := s.acquireInFlight(releaseTitle)
	if !ok {
		return DownloadItem{}, Dispatch{}, &DuplicateError{ExistingID: 0, State: "grabbing"}
	}
	defer releaseFlight()
	if dupID, dupState, isDup := s.findActiveDuplicate(ctx, releaseTitle, true); isDup {
		return DownloadItem{}, Dispatch{}, &DuplicateError{ExistingID: dupID, State: dupState}
	}
	// 3. Enforce VPN Kill-Switch BEFORE any client push or DB write.
	if normProto == "torrent" {
		s.gateMu.RLock()
		gate := s.torrentGate
		s.gateMu.RUnlock()
		if gate != nil {
			if err := gate.CheckTorrent(ctx, grabSourceFromContext(ctx), releaseTitle); err != nil {
				return DownloadItem{}, Dispatch{}, err
			}
		}
	}

	// Malware hygiene guard: record blocked row and NEVER push to a client.
	if IsMalwareFilename(releaseTitle) {
		item, err := s.insertDownload(ctx, in.Target, releaseTitle, normProto, "blocked", "Blocked by hygiene guard: dangerous executable extension", nil, "", 0, in.IndexerID)
		return item, Dispatch{Reason: "hygiene_blocked"}, err
	}

	clients, err := s.enabledForProtocol(ctx, normProto)
	if err != nil {
		return DownloadItem{}, Dispatch{}, err
	}
	if len(clients) == 0 {
		item, err := s.insertDownload(ctx, in.Target, releaseTitle, normProto, "grabbed", "", nil, "", in.SizeBytes, in.IndexerID)
		return item, Dispatch{Reason: "no_client"}, err
	}

	// Fetch HTTP(S) .nzb/.torrent payload ONCE before looping across clients so failover never
	// burns multiple indexer API downloads, and policy-rejected corrupt payloads fail immediately.
	effectiveLink := in.Link
	var sharedPayload fetchedPayload
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(effectiveLink)), "http://") ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(effectiveLink)), "https://") {
		fctx, fcancel := context.WithTimeout(ctx, 25*time.Second)
		originURL := s.resolveReleaseOriginURL(fctx, in.IndexerID, in.IndexerBaseURL, effectiveLink)
		fp, ferr := fetchReleasePayloadWithOrigin(fctx, normProto, effectiveLink, originURL)
		fcancel()
		if ferr != nil {
			// The link is never handed to a download client instead: it carries the indexer key,
			// which would end up in the client's history and logs.
			detail := RedactError(ferr, clients[0].Secret, in.Link)
			if !errors.Is(ferr, errPolicyRejected) {
				detail = "could not fetch the release file from the indexer (" + detail + "); it will be tried again on the next search"
			}
			attempts := []PushAttempt{{
				ClientID:   clients[0].ID,
				ClientName: clients[0].Name,
				OK:         false,
				Detail:     detail,
			}}
			return DownloadItem{}, Dispatch{Attempts: attempts}, &PushError{Protocol: normProto, Attempts: attempts}
		} else if fp.RedirectLink != "" {
			effectiveLink = fp.RedirectLink
		} else {
			sharedPayload = fp
		}
	}

	route := s.planRoute(ctx, normProto, clients, in.SizeBytes)
	attempts := append(make([]PushAttempt, 0, len(clients)), route.skipped...)
	var chosen *clientCreds
	var extID string
	var acceptedItem DownloadItem
	for {
		c, more := route.next(ctx)
		if !more {
			break
		}
		// Persist a dispatch intent row before calling the client so a crash or ambiguous timeout
		// never loses track of a release that may have been accepted externally.
		intentItem, intentErr := s.insertDownload(ctx, in.Target, releaseTitle, normProto, "pending_dispatch", "", &c, "", in.SizeBytes, in.IndexerID)
		if intentErr != nil {
			return DownloadItem{}, Dispatch{}, fmt.Errorf("record dispatch intent for %s: %w", c.Name, intentErr)
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		var id, note string
		var serr error
		clientAtFault := true
		if c.Kind == ClientKindVibarrUsenet {
			if len(sharedPayload.Bytes) == 0 {
				serr = errors.New("Vibarr Built-In Usenet requires a valid NZB payload from the indexer")
				clientAtFault = false
			} else {
				id, serr = s.native.Submit(cctx, c, releaseTitle, sharedPayload.Bytes)
				note = "queued in Vibarr Built-In Usenet"
			}
		} else {
			id, note, serr = s.submitBuiltInTorrent(cctx, c, releaseTitle, effectiveLink, sharedPayload)
		}
		cancel()
		if serr != nil {
			route.giveBack(ctx)
			fault := classifyAddError(serr)
			detail := RedactError(serr, c.Secret, in.Link)
			if fault == faultUnknownOutcome {
				detail += " (it may still have taken the release, so no other client was tried)"
				_ = s.markDispatchUnknown(ctx, intentItem.ID, detail)
			} else {
				_ = s.deletePendingDispatch(ctx, intentItem.ID)
			}
			attempts = append(attempts, PushAttempt{
				ClientID:   c.ID,
				ClientName: c.Name,
				OK:         false,
				Detail:     detail,
			})
			if fault != faultRelease && clientAtFault {
				s.noteClientFailure(c, serr)
			}
			if fault != faultClient {
				break
			}
			continue
		}
		s.health.markUp(c.ID)
		attempts = append(attempts, PushAttempt{
			ClientID:   c.ID,
			ClientName: c.Name,
			OK:         true,
			Detail:     firstNonEmpty(note, "accepted"),
		})
		chosen = &c
		extID = id
		if err := s.finalizeDispatchedDownload(ctx, intentItem.ID, extID); err != nil {
			return DownloadItem{}, Dispatch{}, fmt.Errorf("sent to %s (id %s) but could not record it: %w", chosen.Name, extID, err)
		}
		intentItem.State = "grabbed"
		intentItem.Dispatched = true
		intentItem.ExternalID = extID
		acceptedItem = intentItem
		break
	}

	if chosen == nil {
		s.gateMu.RLock()
		evPub := s.events
		s.gateMu.RUnlock()
		if evPub != nil {
			_, _ = evPub.Publish(ctx, "download.push_failed", map[string]any{
				"source":        grabSourceFromContext(ctx),
				"release_title": releaseTitle,
				"protocol":      normProto,
				"attempts":      attempts,
			}, "download", normProto)
		}
		return DownloadItem{}, Dispatch{Attempts: attempts}, &PushError{Protocol: normProto, Attempts: attempts}
	}

	s.publishFailover(ctx, releaseTitle, normProto, chosen, attempts)
	return acceptedItem, Dispatch{
		Dispatched: true,
		ClientID:   chosen.ID,
		ClientName: chosen.Name,
		ClientKind: chosen.Kind,
		ExternalID: extID,
		Attempts:   attempts,
	}, nil
}

func (s *Service) finalizeDispatchedDownload(ctx context.Context, id int64, externalID string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.db.WriteMain(wctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(wctx,
			"UPDATE downloads SET state = 'grabbed', dispatched = 1, external_id = ?, updated_at = ? WHERE id = ?",
			externalID, now, id,
		)
		return err
	})
}

func (s *Service) markDispatchUnknown(ctx context.Context, id int64, detail string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.db.WriteMain(wctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(wctx,
			"UPDATE downloads SET state = 'dispatch_unknown', dispatched = 0, last_error = ?, updated_at = ? WHERE id = ?",
			RedactString(detail), now, id,
		)
		return err
	})
}

func (s *Service) deletePendingDispatch(ctx context.Context, id int64) error {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.db.WriteMain(wctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(wctx, "DELETE FROM downloads WHERE id = ? AND state = 'pending_dispatch'", id)
		return err
	})
}

func (s *Service) CreateDownloadForTarget(ctx context.Context, target DownloadTarget, releaseTitle, protocol string) (DownloadItem, error) {
	releaseTitle = strings.TrimSpace(releaseTitle)
	if releaseTitle == "" {
		return DownloadItem{}, errors.New("release_title is required")
	}
	normProto, err := NormalizeProtocol(protocol)
	if err != nil {
		return DownloadItem{}, err
	}
	if err := s.ProtocolAllowed(ctx, normProto); err != nil {
		return DownloadItem{}, err
	}
	if blocked, berr := s.IsReleaseBlocklisted(ctx, releaseTitle); berr == nil && blocked {
		return DownloadItem{}, ErrReleaseBlocklisted
	}
	if dupID, dupState, isDup := s.findActiveDuplicate(ctx, releaseTitle, false); isDup {
		return DownloadItem{}, &DuplicateError{ExistingID: dupID, State: dupState}
	}
	// Enforce VPN Kill-Switch BEFORE acquiring db.WriteMain so no DB lock is held during a network probe.
	if normProto == "torrent" {
		s.gateMu.RLock()
		gate := s.torrentGate
		s.gateMu.RUnlock()
		if gate != nil {
			if err := gate.CheckTorrent(ctx, grabSourceFromContext(ctx), releaseTitle); err != nil {
				return DownloadItem{}, err
			}
		}
	}

	state := "grabbed"
	lastErr := ""
	if IsMalwareFilename(releaseTitle) {
		state = "blocked"
		lastErr = "Blocked by hygiene guard: dangerous executable extension"
	}
	return s.insertDownload(ctx, target, releaseTitle, normProto, state, lastErr, nil, "", 0, 0)
}

func (s *Service) insertDownload(ctx context.Context, target DownloadTarget, releaseTitle, protocol, state, lastErr string, client *clientCreds, externalID string, sizeBytes, indexerID int64) (DownloadItem, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	lastErr = RedactString(lastErr)
	if sizeBytes < 0 {
		sizeBytes = 0
	}
	if indexerID < 0 {
		indexerID = 0
	}

	var tidVal, slotVal, epVal, clientIDVal any
	var clientIDPtr *int64
	clientName := ""
	dispatched := 0
	if target.TitleID != nil && *target.TitleID > 0 {
		tidVal = *target.TitleID
	}
	if target.SlotID > 0 {
		slotVal = target.SlotID
	}
	if target.EpisodeID > 0 {
		epVal = target.EpisodeID
	}
	if client != nil && client.ID > 0 {
		cid := client.ID
		clientIDVal = cid
		clientIDPtr = &cid
		clientName = client.Name
		dispatched = 1
	}

	var id int64
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(
			ctx,
			"INSERT INTO downloads (title_id, slot_id, episode_id, client_id, client_name, external_id, dispatched, release_title, protocol, state, size_bytes, indexer_id, last_error, created_at, updated_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id",
			tidVal, slotVal, epVal, clientIDVal, clientName, externalID, dispatched, releaseTitle, protocol, state, sizeBytes, indexerID, lastErr, now, now,
		).Scan(&id)
	})
	if err != nil {
		return DownloadItem{}, err
	}
	return DownloadItem{
		ID:           id,
		TitleID:      target.TitleID,
		SlotID:       target.SlotID,
		EpisodeID:    target.EpisodeID,
		IndexerID:    indexerID,
		ClientID:     clientIDPtr,
		ClientName:   clientName,
		ExternalID:   externalID,
		Dispatched:   dispatched != 0,
		ReleaseTitle: releaseTitle,
		Protocol:     protocol,
		State:        state,
		LastError:    lastErr,
		UpdatedAt:    now,
	}, nil
}

// BlocklistedTitleSet returns a lowercase trimmed set of all release titles in release_blocklist across all media types.
func (s *Service) BlocklistedTitleSet(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT release_title FROM release_blocklist")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var rt string
		if err := rows.Scan(&rt); err != nil {
			return nil, err
		}
		if k := strings.ToLower(strings.TrimSpace(rt)); k != "" {
			out[k] = true
		}
	}
	return out, rows.Err()
}

// IsReleaseBlocklisted checks whether a release title is present in release_blocklist (case-insensitive, across all media types).
func (s *Service) IsReleaseBlocklisted(ctx context.Context, releaseTitle string) (bool, error) {
	key := strings.ToLower(strings.TrimSpace(releaseTitle))
	if key == "" {
		return false, nil
	}
	// SQLite folds only ASCII case, so SQL narrows the rows and the exact comparison is done in Go.
	rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT release_title FROM release_blocklist WHERE release_title LIKE ? ESCAPE '\\'", blocklistLikePattern(key))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var rt string
		if err := rows.Scan(&rt); err != nil {
			return false, err
		}
		if strings.ToLower(strings.TrimSpace(rt)) == key {
			return true, nil
		}
	}
	return false, rows.Err()
}

// blocklistLikePattern turns a folded title into a LIKE pattern where every non-ASCII letter matches any character.
func blocklistLikePattern(key string) string {
	var b strings.Builder
	b.WriteByte('%')
	for _, r := range key {
		switch {
		case r == '%' || r == '_' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r >= utf8.RuneSelf:
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('%')
	return b.String()
}

// PathTo returns the shortest valid transition chain from -> to over ValidTransitions via BFS.
func PathTo(from, to string) ([]string, bool) {
	if from == to {
		return []string{}, true
	}
	type node struct {
		state string
		path  []string
	}
	visited := map[string]bool{from: true}
	q := []node{{state: from}}
	for len(q) > 0 {
		cur := q[0]
		q = q[1:]
		for _, nxt := range ValidTransitions[cur.state] {
			if visited[nxt] {
				continue
			}
			nextPath := append(append([]string(nil), cur.path...), nxt)
			if nxt == to {
				return nextPath, true
			}
			visited[nxt] = true
			q = append(q, node{state: nxt, path: nextPath})
		}
	}
	return nil, false
}

// AdvanceTx advances a download row along ValidTransitions inside an existing transaction using compare-and-set.
func (s *Service) AdvanceTx(ctx context.Context, tx *sql.Tx, id int64, fromState, toState, stagingPath, finalPath, lastErr string) error {
	hops, ok := PathTo(fromState, toState)
	if !ok {
		return fmt.Errorf("invalid state transition: %s -> %s", fromState, toState)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	cur := fromState
	for i, nxt := range hops {
		isLast := i == len(hops)-1
		var res sql.Result
		var err error
		if isLast {
			res, err = tx.ExecContext(
				ctx,
				"UPDATE downloads SET state = ?, staging_path = CASE WHEN ? != '' THEN ? ELSE staging_path END, "+
					"final_path = CASE WHEN ? != '' THEN ? ELSE final_path END, last_error = ?, updated_at = ? WHERE id = ? AND state = ?",
				nxt, stagingPath, stagingPath, finalPath, finalPath, RedactString(lastErr), now, id, cur,
			)
		} else {
			res, err = tx.ExecContext(
				ctx,
				"UPDATE downloads SET state = ?, updated_at = ? WHERE id = ? AND state = ?",
				nxt, now, id, cur,
			)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("concurrent state change on download #%d (expected %s)", id, cur)
		}
		cur = nxt
	}
	return nil
}

// downloadRootSelectSQL resolves the download's library root ID. For already-imported downloads
// with a final_path, it reads ONLY the immutable final_root_id (never mutable slots, episodes,
// title_locations, or main root) so upgrades, prunes, trash restores, and title reassignments
// can never drift historical download records.
const downloadRootSelectSQL = "CASE WHEN d.state = 'imported' AND d.final_path <> '' THEN " +
	"COALESCE(NULLIF(d.final_root_id, ''), '') " +
	"ELSE " +
	"COALESCE(NULLIF(d.final_root_id, ''), NULLIF(s.root_id, ''), NULLIF(e.root_id, ''), NULLIF(tl.root_id, ''), (SELECT lr.id FROM library_roots lr WHERE lr.is_main = 1 LIMIT 1), '') " +
	"END"

// GetDownload loads a single download row by ID with resolved client_name.
func (s *Service) GetDownload(ctx context.Context, id int64) (DownloadItem, error) {
	var d DownloadItem
	var tid, cid sql.NullInt64
	var disp int
	err := s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT d.id, d.title_id, COALESCE(d.slot_id, 0), COALESCE(d.episode_id, 0), COALESCE(d.indexer_id, 0), d.client_id, COALESCE(dc.name, d.client_name, ''), d.external_id, d.dispatched, "+
			"d.release_title, d.protocol, d.state, d.progress_pct, d.staging_path, d.final_path, "+
			downloadRootSelectSQL+", "+
			"d.last_error, d.updated_at "+
			"FROM downloads d LEFT JOIN download_clients dc ON dc.id = d.client_id "+
			"LEFT JOIN slots s ON s.id = d.slot_id LEFT JOIN episodes e ON e.id = d.episode_id LEFT JOIN title_locations tl ON tl.title_id = d.title_id "+
			"WHERE d.id = ?",
		id,
	).Scan(&d.ID, &tid, &d.SlotID, &d.EpisodeID, &d.IndexerID, &cid, &d.ClientName, &d.ExternalID, &disp, &d.ReleaseTitle, &d.Protocol, &d.State, &d.ProgressPct, &d.StagingPath, &d.FinalPath, &d.RootID, &d.LastError, &d.UpdatedAt)
	if err != nil {
		return DownloadItem{}, err
	}
	if tid.Valid {
		v := tid.Int64
		d.TitleID = &v
	}
	if cid.Valid {
		v := cid.Int64
		d.ClientID = &v
	}
	d.Dispatched = disp != 0
	d.RootUnresolved = d.State == "imported" && d.FinalPath != "" && d.RootID == ""
	return d, nil
}

// ListActiveDownloads returns all downloads not yet imported, failed, or blocked.
func (s *Service) ListActiveDownloads(ctx context.Context) ([]DownloadItem, error) {
	rows, err := s.db.ReadMain().QueryContext(
		ctx,
		"SELECT d.id, d.title_id, COALESCE(d.slot_id, 0), COALESCE(d.episode_id, 0), COALESCE(d.indexer_id, 0), d.client_id, COALESCE(dc.name, d.client_name, ''), d.external_id, d.dispatched, "+
			"d.release_title, d.protocol, d.state, d.progress_pct, d.staging_path, d.final_path, "+
			downloadRootSelectSQL+", "+
			"d.last_error, d.updated_at "+
			"FROM downloads d LEFT JOIN download_clients dc ON dc.id = d.client_id "+
			"LEFT JOIN slots s ON s.id = d.slot_id LEFT JOIN episodes e ON e.id = d.episode_id LEFT JOIN title_locations tl ON tl.title_id = d.title_id "+
			"WHERE d.state IN ('grabbed','downloading','completed','stable','unpacked') ORDER BY d.id ASC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DownloadItem{}
	for rows.Next() {
		var d DownloadItem
		var tid, cid sql.NullInt64
		var disp int
		if err := rows.Scan(&d.ID, &tid, &d.SlotID, &d.EpisodeID, &d.IndexerID, &cid, &d.ClientName, &d.ExternalID, &disp, &d.ReleaseTitle, &d.Protocol, &d.State, &d.ProgressPct, &d.StagingPath, &d.FinalPath, &d.RootID, &d.LastError, &d.UpdatedAt); err != nil {
			return nil, err
		}
		if tid.Valid {
			v := tid.Int64
			d.TitleID = &v
		}
		if cid.Valid {
			v := cid.Int64
			d.ClientID = &v
		}
		d.Dispatched = disp != 0
		out = append(out, d)
	}
	return out, rows.Err()
}

// Transition advances a download strictly along the durable import state machine.
func (s *Service) Transition(ctx context.Context, id int64, nextState string) (DownloadItem, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var out DownloadItem
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var curState string
		if err := tx.QueryRowContext(ctx, "SELECT state FROM downloads WHERE id = ?", id).Scan(&curState); err != nil {
			return err
		}
		allowed := false
		for _, cand := range ValidTransitions[curState] {
			if cand == nextState {
				allowed = true
				break
			}
		}
		if !allowed {
			return errors.New("invalid state transition: " + curState + " -> " + nextState)
		}
		var tid, cid sql.NullInt64
		var disp int
		err := tx.QueryRowContext(
			ctx,
			"UPDATE downloads SET state = ?, updated_at = ? WHERE id = ? AND state = ? "+
				"RETURNING id, title_id, COALESCE(slot_id, 0), COALESCE(episode_id, 0), client_id, client_name, external_id, dispatched, release_title, protocol, state, progress_pct, staging_path, final_path, last_error, updated_at",
			nextState, now, id, curState,
		).Scan(&out.ID, &tid, &out.SlotID, &out.EpisodeID, &cid, &out.ClientName, &out.ExternalID, &disp, &out.ReleaseTitle, &out.Protocol, &out.State, &out.ProgressPct, &out.StagingPath, &out.FinalPath, &out.LastError, &out.UpdatedAt)
		if tid.Valid {
			v := tid.Int64
			out.TitleID = &v
		}
		if cid.Valid {
			v := cid.Int64
			out.ClientID = &v
		}
		out.Dispatched = disp != 0
		if err == nil && (nextState == "failed" || nextState == "blocked") {
			ReleaseGrabbedTargetsTx(ctx, tx, out.ID, out.TitleID, out.SlotID, out.EpisodeID, now)
		}
		return err
	})
	return out, err
}

func (s *Service) ListDownloads(ctx context.Context, limit int) ([]DownloadItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	return s.ListDownloadsPage(ctx, ListFilter{}, limit, 0)
}

// ListFilter narrows the download history. The zero value matches every download.
type ListFilter struct {
	// Search keeps downloads whose release title contains the text, ignoring case.
	Search string
	// States keeps downloads in any of these states (empty = every state).
	States []string
}

func (f ListFilter) where() (string, []any) {
	var conds []string
	var args []any
	if q := strings.TrimSpace(f.Search); q != "" {
		conds = append(conds, "d.release_title LIKE ? "+db.LikeEscape)
		args = append(args, db.ContainsPattern(q))
	}
	if len(f.States) > 0 {
		conds = append(conds, "d.state IN (?"+strings.Repeat(",?", len(f.States)-1)+")")
		for _, st := range f.States {
			args = append(args, st)
		}
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// CountDownloads returns how many downloads match the filter.
func (s *Service) CountDownloads(ctx context.Context, filter ListFilter) (int, error) {
	where, args := filter.where()
	var n int
	err := s.db.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM downloads d"+where, args...).Scan(&n)
	return n, err
}

// ListDownloadsPage returns one newest-first page of the download history.
func (s *Service) ListDownloadsPage(ctx context.Context, filter ListFilter, limit, offset int) ([]DownloadItem, error) {
	where, args := filter.where()
	args = append(args, limit, max(offset, 0))
	rows, err := s.db.ReadMain().QueryContext(
		ctx,
		"SELECT d.id, d.title_id, COALESCE(d.slot_id, 0), COALESCE(d.episode_id, 0), COALESCE(d.indexer_id, 0), d.client_id, COALESCE(dc.name, d.client_name, ''), d.external_id, d.dispatched, "+
			"d.release_title, d.protocol, d.state, d.progress_pct, d.staging_path, d.final_path, "+
			downloadRootSelectSQL+", "+
			"d.last_error, d.updated_at "+
			"FROM downloads d LEFT JOIN download_clients dc ON dc.id = d.client_id "+
			"LEFT JOIN slots s ON s.id = d.slot_id LEFT JOIN episodes e ON e.id = d.episode_id LEFT JOIN title_locations tl ON tl.title_id = d.title_id"+where+" ORDER BY d.id DESC LIMIT ? OFFSET ?",
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []DownloadItem{}
	for rows.Next() {
		var d DownloadItem
		var tid, cid sql.NullInt64
		var disp int
		if err := rows.Scan(&d.ID, &tid, &d.SlotID, &d.EpisodeID, &d.IndexerID, &cid, &d.ClientName, &d.ExternalID, &disp, &d.ReleaseTitle, &d.Protocol, &d.State, &d.ProgressPct, &d.StagingPath, &d.FinalPath, &d.RootID, &d.LastError, &d.UpdatedAt); err != nil {
			return nil, err
		}
		if tid.Valid {
			v := tid.Int64
			d.TitleID = &v
		}
		if cid.Valid {
			v := cid.Int64
			d.ClientID = &v
		}
		d.Dispatched = disp != 0
		d.RootUnresolved = d.State == "imported" && d.FinalPath != "" && d.RootID == ""
		out = append(out, d)
	}
	return out, rows.Err()
}

// resolveReleaseOriginURL returns the indexer origin URL used to constrain whether a release link
// may dial private/loopback addresses. If the grab identifies its indexer (or explicit origin),
// that indexer's base URL is used directly. Otherwise, in mixed public+private indexer setups,
// a release link may target a private address only if its hostname matches a configured enabled
// private indexer; any other target is pinned to a public origin so a public indexer cannot
// smuggle arbitrary LAN/loopback targets into Grab or On-Demand streaming.
func (s *Service) resolveReleaseOriginURL(ctx context.Context, indexerID int64, explicitOrigin, releaseLink string) string {
	if explicitOrigin = strings.TrimSpace(explicitOrigin); explicitOrigin != "" {
		return explicitOrigin
	}
	if s == nil || s.db == nil {
		return ""
	}
	if indexerID > 0 {
		var baseURL string
		if err := s.db.Main.QueryRowContext(ctx, "SELECT base_url FROM indexers WHERE id = ?", indexerID).Scan(&baseURL); err == nil {
			if baseURL = strings.TrimSpace(baseURL); baseURL != "" {
				return baseURL
			}
		}
	}
	linkHost := ""
	if lu, lerr := url.Parse(strings.TrimSpace(releaseLink)); lerr == nil {
		linkHost = strings.ToLower(strings.TrimSuffix(lu.Hostname(), "."))
	}
	rows, err := s.db.Main.QueryContext(ctx, "SELECT base_url FROM indexers WHERE enabled = 1")
	if err != nil {
		return ""
	}
	defer rows.Close()
	firstPublic := ""
	privateHostMatch := false
	for rows.Next() {
		var baseURL string
		if err := rows.Scan(&baseURL); err != nil {
			return ""
		}
		u, perr := url.Parse(strings.TrimSpace(baseURL))
		if perr != nil || u.Hostname() == "" {
			continue
		}
		idxHost := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		if classifyReleaseHost(ctx, idxHost).anyPrivate {
			if linkHost != "" && linkHost == idxHost {
				privateHostMatch = true
			}
			continue
		}
		if firstPublic == "" {
			firstPublic = strings.TrimSpace(baseURL)
		}
	}
	if privateHostMatch {
		return ""
	}
	return firstPublic
}

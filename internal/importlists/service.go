package importlists

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/netguard"
	"github.com/vibarr/vibarr/internal/requests"
)

const (
	MaxImportLists     = 50
	MaxURLChars        = 1024
	MaxNameRunes       = 120
	MaxFeedBytes       = 2 << 20 // 2 MiB wire and decompressed cap
	MaxFeedEntries     = 500
	MaxRedirects       = 3
	MinSyncIntervalMin = 15
	MaxSyncIntervalMin = 10080 // 7 days
	DefaultIntervalMin = 360
	MinMaxPerSync      = 1
	MaxMaxPerSync      = 50
	DefaultMaxPerSync  = 20
	FetchTimeout       = 20 * time.Second
	DefaultPollEvery   = 5 * time.Minute
	InitialLoopDelay   = 60 * time.Second
	VaultAAD           = "import_lists.url"

	maskToken          = "••••••••"
	maxXMLDepth        = 32
	maxXMLElementBytes = 256 << 10
	maxLookupsPerSync  = 75
	maxResolvedCache   = 5000
)

var (
	ErrNotFound       = errors.New("import list not found")
	ErrTooManyLists   = errors.New("maximum number of import lists (50) reached")
	ErrInvalidInput   = errors.New("invalid import list configuration")
	ErrFeedTooLarge   = errors.New("import list feed exceeds the 2 MiB size limit")
	ErrFeedMalformed  = errors.New("import list feed could not be parsed as RSS, Atom, or JSON")
	ErrSyncInProgress = errors.New("this import list is already syncing")
	ErrNoOwnerAccount = errors.New("no owner account exists to submit import list requests")
	ErrMissingService = errors.New("import list dependencies are not configured")
)

var (
	imdbIDRe       = regexp.MustCompile(`\b(tt[0-9]{7,10})\b`)
	tmdbURLRe      = regexp.MustCompile(`themoviedb\.org/(movie|tv)/([0-9]{1,10})\b`)
	titleParenYear = regexp.MustCompile(`^(.*?)\s*[\(\[](19[0-9]{2}|20[0-9]{2})[\)\]]\s*$`)
	letterboxdHead = regexp.MustCompile(`^(.*?),\s*(19[0-9]{2}|20[0-9]{2})(?:\s*-\s*.*)?$`)
)

var sensitiveQueryKeys = map[string]bool{
	"username": true, "user": true, "u": true, "password": true, "pass": true, "pwd": true, "p": true,
	"token": true, "access_token": true, "auth": true, "authorization": true, "key": true, "apikey": true,
	"api_key": true, "secret": true, "sig": true, "signature": true, "session": true, "sid": true,
	"hash": true, "login": true, "code": true, "jwt": true, "rss_key": true, "feed_token": true,
}

// ImportList represents a row from import_lists with its URL always redacted for API responses.
type ImportList struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	URL             string `json:"url"`
	MediaType       string `json:"media_type"`
	Enabled         bool   `json:"enabled"`
	AutoApprove     bool   `json:"auto_approve"`
	AutoGrab        bool   `json:"auto_grab"`
	MaxPerSync      int    `json:"max_per_sync"`
	SyncIntervalMin int    `json:"sync_interval_min"`
	LastSyncedAt    string `json:"last_synced_at"`
	LastAddedCount  int    `json:"last_added_count"`
	LastError       string `json:"last_error"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
}

// CreateInput creates a new external watchlist/RSS/JSON sync list.
type CreateInput struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	URL             string `json:"url"`
	MediaType       string `json:"media_type"`
	Enabled         *bool  `json:"enabled"`
	AutoApprove     *bool  `json:"auto_approve"`
	AutoGrab        *bool  `json:"auto_grab"`
	MaxPerSync      int    `json:"max_per_sync"`
	SyncIntervalMin int    `json:"sync_interval_min"`
}

// UpdateInput updates an existing import list.
type UpdateInput struct {
	Name            *string `json:"name"`
	Kind            *string `json:"kind"`
	URL             *string `json:"url"`
	MediaType       *string `json:"media_type"`
	Enabled         *bool   `json:"enabled"`
	AutoApprove     *bool   `json:"auto_approve"`
	AutoGrab        *bool   `json:"auto_grab"`
	MaxPerSync      *int    `json:"max_per_sync"`
	SyncIntervalMin *int    `json:"sync_interval_min"`
}

// SyncResult summarizes one import list sync pass.
type SyncResult struct {
	List           ImportList `json:"list"`
	ParsedItems    int        `json:"parsed_items"`
	AddedCount     int        `json:"added_count"`
	SkippedLibrary int        `json:"skipped_library"`
	SkippedOpen    int        `json:"skipped_open"`
	SkippedBlocked int        `json:"skipped_blocked"`
	Unresolved     int        `json:"unresolved"`
}

// ResolvedMedia is a verified TMDB record returned by TMDBResolver.
type ResolvedMedia struct {
	TMDBID    int64
	MediaType string // "movie" | "tv"
	Title     string
	Year      int
}

// TMDBResolver resolves feed candidates into verified TMDB IDs and canonical titles.
type TMDBResolver interface {
	LookupByTMDBID(ctx context.Context, mediaType string, tmdbID int64) (*ResolvedMedia, error)
	FindByIMDbID(ctx context.Context, imdbID string, preferredMediaType string) (*ResolvedMedia, error)
	SearchByTitleYear(ctx context.Context, mediaType string, title string, year int) (*ResolvedMedia, error)
}

// FeedCandidate is an unverified entry extracted from an RSS, Atom, or JSON feed.
type FeedCandidate struct {
	TMDBID    int64
	IMDbID    string
	MediaType string // "", "movie", or "tv"
	Title     string
	Year      int
}

// Service manages external public watchlist / RSS / JSON feeds and syncs them into requests.
type Service struct {
	db       *db.Manager
	requests *requests.Service
	resolver TMDBResolver
	gatesFn  func() requests.Gates
	onSubmit func(ctx context.Context, res requests.SubmitResult)

	mu                    sync.Mutex
	inFlight              map[int64]bool
	resolved              map[string]int64
	httpClient            *http.Client
	allowLoopbackForTests bool
	pollInterval          time.Duration
	initialDelay          time.Duration
	nowFn                 func() time.Time
}

// NewService constructs an SSRF-hardened external watchlist/RSS/JSON sync service.
func NewService(dbm *db.Manager, reqSvc *requests.Service, resolver TMDBResolver) *Service {
	return &Service{
		db:           dbm,
		requests:     reqSvc,
		resolver:     resolver,
		inFlight:     make(map[int64]bool),
		resolved:     make(map[string]int64),
		httpClient:   netguard.NewPublicHTTPClient(FetchTimeout, MaxRedirects),
		pollInterval: DefaultPollEvery,
		initialDelay: InitialLoopDelay,
		nowFn:        func() time.Time { return time.Now().UTC() },
	}
}

// SetGatesProvider wires the server's request gates (e.g. GlobalBlock) into SubmitWorkflow.
func (s *Service) SetGatesProvider(fn func() requests.Gates) {
	s.mu.Lock()
	s.gatesFn = fn
	s.mu.Unlock()
}

// SetOnRequestSubmitted registers an optional callback fired whenever a list sync creates a request.
func (s *Service) SetOnRequestSubmitted(fn func(ctx context.Context, res requests.SubmitResult)) {
	s.mu.Lock()
	s.onSubmit = fn
	s.mu.Unlock()
}

// SetHTTPClientForTests overrides the HTTP client and loopback policy in unit tests only.
func (s *Service) SetHTTPClientForTests(client *http.Client, allowLoopback bool) {
	s.mu.Lock()
	if client != nil {
		s.httpClient = client
	}
	s.allowLoopbackForTests = allowLoopback
	s.mu.Unlock()
}

// SetScheduleForTests overrides background polling intervals in unit tests.
func (s *Service) SetScheduleForTests(initialDelay, pollInterval time.Duration, nowFn func() time.Time) {
	s.mu.Lock()
	if initialDelay > 0 {
		s.initialDelay = initialDelay
	}
	if pollInterval > 0 {
		s.pollInterval = pollInterval
	}
	if nowFn != nil {
		s.nowFn = nowFn
	}
	s.mu.Unlock()
}

// RedactURL masks embedded credentials, sensitive query values, and long opaque path tokens.
func RedactURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return maskToken
	}
	var b strings.Builder
	b.WriteString(strings.ToLower(u.Scheme))
	b.WriteString("://")
	if u.User != nil {
		b.WriteString(maskToken)
		b.WriteByte('@')
	}
	b.WriteString(u.Host)

	segs := strings.Split(u.EscapedPath(), "/")
	for i, seg := range segs {
		if looksLikeOpaqueToken(seg) {
			segs[i] = seg[:4] + maskToken
		}
	}
	b.WriteString(strings.Join(segs, "/"))

	if u.RawQuery != "" {
		parts := strings.Split(u.RawQuery, "&")
		for i, part := range parts {
			k, v, hasVal := strings.Cut(part, "=")
			if !hasVal {
				continue
			}
			dk, _ := url.QueryUnescape(k)
			if sensitiveQueryKeys[strings.ToLower(strings.TrimSpace(dk))] || len(v) >= 16 {
				parts[i] = k + "=" + maskToken
			}
		}
		b.WriteByte('?')
		b.WriteString(strings.Join(parts, "&"))
	}
	return b.String()
}

func looksLikeOpaqueToken(seg string) bool {
	if len(seg) < 24 {
		return false
	}
	stem := seg
	if i := strings.LastIndexByte(stem, '.'); i > 0 && len(stem)-i <= 6 {
		stem = stem[:i]
	}
	if len(stem) < 24 {
		return false
	}
	// Preserve human-readable hyphenated slugs that have no digits, while masking mixed alphanumeric tokens.
	digits := 0
	for i := 0; i < len(stem); i++ {
		c := stem[i]
		switch {
		case c >= '0' && c <= '9':
			digits++
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-' || c == '_' || c == '%' || c == '=':
		default:
			return false
		}
	}
	return digits > 0
}

// RedactError scrubs rawURL and any *url.Error embedded URLs from an error message.
func RedactError(rawURL string, err error) string {
	if err == nil {
		return ""
	}
	var ue *url.Error
	var msg string
	if errors.As(err, &ue) {
		target := rawURL
		if ue.URL != "" {
			target = ue.URL
		}
		msg = fmt.Sprintf("fetch %s: %v", RedactURL(target), ue.Err)
	} else {
		msg = err.Error()
	}
	if rawURL != "" {
		msg = strings.ReplaceAll(msg, rawURL, RedactURL(rawURL))
	}
	msg = sanitizeText(msg, 400)
	return msg
}

// ValidateFeedURL validates that raw is an https:// public URL within 1024 chars without credentials.
func ValidateFeedURL(raw string) (*url.URL, error) {
	return validateFeedURL(raw, false)
}

func validateFeedURL(raw string, allowLoopback bool) (*url.URL, error) {
	u, err := netguard.ValidatePublicURL(raw, MaxURLChars, allowLoopback)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	return u, nil
}

func clampMaxPerSync(n int) int {
	if n < MinMaxPerSync {
		return MinMaxPerSync
	}
	if n > MaxMaxPerSync {
		return MaxMaxPerSync
	}
	return n
}

func clampSyncInterval(n int) int {
	if n < MinSyncIntervalMin {
		return MinSyncIntervalMin
	}
	if n > MaxSyncIntervalMin {
		return MaxSyncIntervalMin
	}
	return n
}

func normalizeKind(raw string) (string, error) {
	k := strings.ToLower(strings.TrimSpace(raw))
	if k == "" {
		return "rss", nil
	}
	switch k {
	case "rss", "imdb_rss", "letterboxd_rss", "json", "tmdb_json":
		return k, nil
	default:
		return "", fmt.Errorf("%w: unsupported list kind %q", ErrInvalidInput, raw)
	}
}

func normalizeMediaType(raw string) (string, error) {
	mt := strings.ToLower(strings.TrimSpace(raw))
	if mt == "" {
		return "movie", nil
	}
	switch mt {
	case "movie", "tv":
		return mt, nil
	default:
		return "", fmt.Errorf("%w: media_type must be 'movie' or 'tv'", ErrInvalidInput)
	}
}

func validateName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", fmt.Errorf("%w: list name is required", ErrInvalidInput)
	}
	if utf8.RuneCountInString(name) > MaxNameRunes {
		return "", fmt.Errorf("%w: list name cannot exceed %d characters", ErrInvalidInput, MaxNameRunes)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%w: list name must not contain control characters", ErrInvalidInput)
		}
	}
	return name, nil
}

func sanitizeText(s string, maxRunes int) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if r == '\n' || r == '\r' || r == '\t' {
			r = ' '
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		n++
		if n >= maxRunes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func (s *Service) decryptStoredURL(stored string) string {
	stored = strings.TrimSpace(stored)
	if s.db != nil && strings.HasPrefix(stored, "v1:") {
		if plain, err := s.db.DecryptSecret(VaultAAD, stored); err == nil {
			return strings.TrimSpace(plain)
		}
	}
	return stored
}

type storedRow struct {
	list   ImportList
	rawURL string
}

func (s *Service) scanRow(scanner interface {
	Scan(dest ...any) error
}) (storedRow, error) {
	var r storedRow
	var enabledInt, autoGrabInt int
	err := scanner.Scan(
		&r.list.ID,
		&r.list.Name,
		&r.list.Kind,
		&r.rawURL,
		&r.list.MediaType,
		&enabledInt,
		&autoGrabInt,
		&r.list.MaxPerSync,
		&r.list.SyncIntervalMin,
		&r.list.LastSyncedAt,
		&r.list.LastAddedCount,
		&r.list.LastError,
		&r.list.CreatedAt,
		&r.list.UpdatedAt,
	)
	if err != nil {
		return storedRow{}, err
	}
	r.rawURL = s.decryptStoredURL(r.rawURL)
	r.list.URL = RedactURL(r.rawURL)
	r.list.Enabled = enabledInt != 0
	r.list.AutoApprove = autoGrabInt != 0
	r.list.AutoGrab = r.list.AutoApprove
	r.list.MaxPerSync = clampMaxPerSync(r.list.MaxPerSync)
	r.list.SyncIntervalMin = clampSyncInterval(r.list.SyncIntervalMin)
	if r.rawURL != "" && r.list.LastError != "" {
		r.list.LastError = strings.ReplaceAll(r.list.LastError, r.rawURL, r.list.URL)
	}
	return r, nil
}

const selectColumns = `id, name, kind, url, media_type, enabled, auto_grab, max_per_sync, sync_interval_min, last_synced_at, last_added_count, last_error, created_at, updated_at`

// List returns all configured import lists with redacted URLs.
func (s *Service) List(ctx context.Context) ([]ImportList, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT "+selectColumns+" FROM import_lists ORDER BY id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []ImportList{}
	for rows.Next() {
		sr, err := s.scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sr.list)
	}
	return out, rows.Err()
}

// Get returns a single import list by ID with its URL redacted.
func (s *Service) Get(ctx context.Context, id int64) (ImportList, error) {
	sr, err := s.getStored(ctx, id)
	if err != nil {
		return ImportList{}, err
	}
	return sr.list, nil
}

func (s *Service) getStored(ctx context.Context, id int64) (storedRow, error) {
	if id <= 0 {
		return storedRow{}, ErrNotFound
	}
	row := s.db.ReadMain().QueryRowContext(ctx, "SELECT "+selectColumns+" FROM import_lists WHERE id = ?", id)
	sr, err := s.scanRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return storedRow{}, ErrNotFound
	}
	return sr, err
}

// Create validates and persists a new external watchlist/RSS/JSON list.
func (s *Service) Create(ctx context.Context, in CreateInput) (ImportList, error) {
	name, err := validateName(in.Name)
	if err != nil {
		return ImportList{}, err
	}
	kind, err := normalizeKind(in.Kind)
	if err != nil {
		return ImportList{}, err
	}
	mt, err := normalizeMediaType(in.MediaType)
	if err != nil {
		return ImportList{}, err
	}
	s.mu.Lock()
	allowLoop := s.allowLoopbackForTests
	now := s.nowFn().UTC().Format(time.RFC3339)
	s.mu.Unlock()

	parsedURL, err := validateFeedURL(in.URL, allowLoop)
	if err != nil {
		return ImportList{}, err
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	autoApprove := false
	if in.AutoApprove != nil {
		autoApprove = *in.AutoApprove
	} else if in.AutoGrab != nil {
		autoApprove = *in.AutoGrab
	}
	maxPerSync := DefaultMaxPerSync
	if in.MaxPerSync != 0 {
		maxPerSync = clampMaxPerSync(in.MaxPerSync)
	}
	intervalMin := DefaultIntervalMin
	if in.SyncIntervalMin != 0 {
		intervalMin = clampSyncInterval(in.SyncIntervalMin)
	}

	var id int64
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var count int
		if cerr := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM import_lists").Scan(&count); cerr != nil {
			return cerr
		}
		if count >= MaxImportLists {
			return ErrTooManyLists
		}
		return tx.QueryRowContext(ctx, `
			INSERT INTO import_lists (
				name, kind, url, media_type, enabled, auto_grab, max_per_sync, sync_interval_min,
				last_synced_at, last_added_count, last_error, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', 0, '', ?, ?) RETURNING id`,
			name, kind, parsedURL.String(), mt, boolToInt(enabled), boolToInt(autoApprove),
			maxPerSync, intervalMin, now, now,
		).Scan(&id)
	})
	if err != nil {
		return ImportList{}, err
	}
	return s.Get(ctx, id)
}

// Update modifies an existing import list, preserving the stored URL if a redacted placeholder is sent.
func (s *Service) Update(ctx context.Context, id int64, in UpdateInput) (ImportList, error) {
	cur, err := s.getStored(ctx, id)
	if err != nil {
		return ImportList{}, err
	}

	name := cur.list.Name
	if in.Name != nil {
		name, err = validateName(*in.Name)
		if err != nil {
			return ImportList{}, err
		}
	}
	kind := cur.list.Kind
	if in.Kind != nil {
		kind, err = normalizeKind(*in.Kind)
		if err != nil {
			return ImportList{}, err
		}
	}
	mt := cur.list.MediaType
	if in.MediaType != nil {
		mt, err = normalizeMediaType(*in.MediaType)
		if err != nil {
			return ImportList{}, err
		}
	}

	s.mu.Lock()
	allowLoop := s.allowLoopbackForTests
	now := s.nowFn().UTC().Format(time.RFC3339)
	s.mu.Unlock()

	rawURL := cur.rawURL
	urlChanged := false
	if in.URL != nil {
		candidate := strings.TrimSpace(*in.URL)
		if candidate != "" && !strings.Contains(candidate, "•••") && candidate != cur.list.URL {
			parsedURL, uerr := validateFeedURL(candidate, allowLoop)
			if uerr != nil {
				return ImportList{}, uerr
			}
			rawURL = parsedURL.String()
			urlChanged = rawURL != cur.rawURL
		}
	}
	enabled := cur.list.Enabled
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	autoApprove := cur.list.AutoApprove
	if in.AutoApprove != nil {
		autoApprove = *in.AutoApprove
	} else if in.AutoGrab != nil {
		autoApprove = *in.AutoGrab
	}
	maxPerSync := cur.list.MaxPerSync
	if in.MaxPerSync != nil {
		maxPerSync = clampMaxPerSync(*in.MaxPerSync)
	}
	intervalMin := cur.list.SyncIntervalMin
	if in.SyncIntervalMin != nil {
		intervalMin = clampSyncInterval(*in.SyncIntervalMin)
	}

	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		query := `UPDATE import_lists SET name = ?, kind = ?, url = ?, media_type = ?, enabled = ?, auto_grab = ?, max_per_sync = ?, sync_interval_min = ?, updated_at = ?`
		args := []any{name, kind, rawURL, mt, boolToInt(enabled), boolToInt(autoApprove), maxPerSync, intervalMin, now}
		if urlChanged {
			query += `, last_error = ''`
		}
		query += ` WHERE id = ?`
		args = append(args, id)
		res, e := tx.ExecContext(ctx, query, args...)
		if e != nil {
			return e
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return ImportList{}, err
	}
	return s.Get(ctx, id)
}

// Delete removes an import list by ID.
func (s *Service) Delete(ctx context.Context, id int64) error {
	if id <= 0 {
		return ErrNotFound
	}
	var deleted bool
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, e := tx.ExecContext(ctx, "DELETE FROM import_lists WHERE id = ?", id)
		if e != nil {
			return e
		}
		aff, _ := res.RowsAffected()
		deleted = aff > 0
		return nil
	})
	if err != nil {
		return err
	}
	if !deleted {
		return ErrNotFound
	}
	return nil
}

// RunLoop polls due enabled import lists every 5 minutes.
func (s *Service) RunLoop(ctx context.Context) {
	s.mu.Lock()
	initDelay := s.initialDelay
	pollEvery := s.pollInterval
	s.mu.Unlock()

	timer := time.NewTimer(initDelay)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.SyncDue(ctx)
			timer.Reset(pollEvery)
		}
	}
}

// SyncDue syncs all enabled import lists whose sync_interval_min has elapsed.
func (s *Service) SyncDue(ctx context.Context) {
	rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT "+selectColumns+" FROM import_lists WHERE enabled = 1 ORDER BY id ASC")
	if err != nil {
		return
	}
	var dueIDs []int64
	s.mu.Lock()
	now := s.nowFn().UTC()
	s.mu.Unlock()

	for rows.Next() {
		sr, serr := s.scanRow(rows)
		if serr != nil {
			continue
		}
		if isListDue(sr.list, now) {
			dueIDs = append(dueIDs, sr.list.ID)
		}
	}
	_ = rows.Close()

	for _, id := range dueIDs {
		if ctx.Err() != nil {
			return
		}
		syncCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		_, _ = s.SyncList(syncCtx, id)
		cancel()
	}
}

func isListDue(list ImportList, now time.Time) bool {
	if !list.Enabled {
		return false
	}
	if strings.TrimSpace(list.LastSyncedAt) == "" {
		return true
	}
	last, err := time.Parse(time.RFC3339, strings.TrimSpace(list.LastSyncedAt))
	if err != nil {
		return true
	}
	interval := time.Duration(clampSyncInterval(list.SyncIntervalMin)) * time.Minute
	return !now.Before(last.Add(interval))
}

// SyncList fetches, parses, resolves, and submits up to max_per_sync verified items for one list.
func (s *Service) SyncList(ctx context.Context, id int64) (SyncResult, error) {
	if s.db == nil || s.requests == nil || s.resolver == nil {
		return SyncResult{}, ErrMissingService
	}
	sr, err := s.getStored(ctx, id)
	if err != nil {
		return SyncResult{}, err
	}

	s.mu.Lock()
	if s.inFlight[id] {
		s.mu.Unlock()
		return SyncResult{List: sr.list}, ErrSyncInProgress
	}
	s.inFlight[id] = true
	client := s.httpClient
	allowLoop := s.allowLoopbackForTests
	gatesFn := s.gatesFn
	onSubmit := s.onSubmit
	nowFn := s.nowFn
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.inFlight, id)
		s.mu.Unlock()
	}()

	// The outcome is saved even when the sync itself was cancelled or timed out.
	newSaveCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	}

	recordFailure := func(syncErr error) (SyncResult, error) {
		saveCtx, cancelSave := newSaveCtx()
		defer cancelSave()
		redacted := RedactError(sr.rawURL, syncErr)
		stamp := nowFn().UTC().Format(time.RFC3339)
		if err := s.db.WriteMain(saveCtx, func(tx *sql.Tx) error {
			_, e := tx.ExecContext(saveCtx,
				"UPDATE import_lists SET last_synced_at = ?, last_added_count = 0, last_error = ?, updated_at = ? WHERE id = ?",
				stamp, redacted, stamp, id,
			)
			return e
		}); err != nil {
			slog.Warn("import list sync outcome could not be saved", "list_id", id, "err", err)
		}
		updated, gerr := s.Get(saveCtx, id)
		if gerr != nil {
			sr.list.LastError = redacted
			updated = sr.list
		}
		return SyncResult{List: updated}, fmt.Errorf("%s", redacted)
	}

	// Re-validate stored URL before dialing at sync time.
	parsedURL, err := validateFeedURL(sr.rawURL, allowLoop)
	if err != nil {
		return recordFailure(err)
	}

	ownerID, ownerUsername, err := s.lookupPrimaryOwner(ctx)
	if err != nil {
		return recordFailure(err)
	}

	bodyBytes, err := fetchCappedFeed(ctx, client, parsedURL.String())
	if err != nil {
		return recordFailure(err)
	}

	candidates, err := ParseFeed(bodyBytes, sr.list.Kind)
	if err != nil {
		return recordFailure(err)
	}

	maxAdd := clampMaxPerSync(sr.list.MaxPerSync)
	listMT := sr.list.MediaType
	if listMT != "tv" {
		listMT = "movie"
	}

	who := requests.Requester{
		UserID:      ownerID,
		Username:    ownerUsername,
		Role:        "owner",
		IsOwner:     sr.list.AutoApprove,
		AutoApprove: sr.list.AutoApprove,
	}
	var gates requests.Gates
	if gatesFn != nil {
		gates = gatesFn()
		// Owner import lists are never gated by the household member-requests switch.
		gates.MemberRequestsEnabled = nil
	}

	var res SyncResult
	res.ParsedItems = len(candidates)

	seenKeys := make(map[string]bool, len(candidates))
	lookups := 0

	for _, cand := range candidates {
		if ctx.Err() != nil {
			return recordFailure(ctx.Err())
		}
		if res.AddedCount >= maxAdd || lookups >= maxLookupsPerSync {
			break
		}

		targetMT := listMT
		if cand.MediaType == "movie" || cand.MediaType == "tv" {
			// Skip entries explicitly typed for a different media type than this list.
			if cand.MediaType != listMT {
				continue
			}
			targetMT = cand.MediaType
		}

		// Fast local dedup when the TMDB ID is in the feed or known from an earlier sync, before hitting the TMDB API.
		cacheKey := resolvedCacheKey(cand, targetMT)
		knownID := cand.TMDBID
		if knownID == 0 && cacheKey != "" {
			s.mu.Lock()
			knownID = s.resolved[cacheKey]
			s.mu.Unlock()
		}
		if knownID > 0 {
			key := fmt.Sprintf("%s:%d", targetMT, knownID)
			if seenKeys[key] {
				continue
			}
			if s.alreadyInLibrary(ctx, targetMT, knownID) {
				seenKeys[key] = true
				res.SkippedLibrary++
				continue
			}
			if s.hasOpenRequest(ctx, targetMT, knownID) {
				seenKeys[key] = true
				res.SkippedOpen++
				continue
			}
			if s.deniedBefore(ctx, targetMT, knownID) {
				seenKeys[key] = true
				res.SkippedBlocked++
				continue
			}
		}

		lookups++
		resolved, rerr := s.resolveCandidate(ctx, cand, targetMT)
		if rerr != nil || resolved == nil || resolved.TMDBID <= 0 || strings.TrimSpace(resolved.Title) == "" {
			res.Unresolved++
			continue
		}
		if resolved.MediaType != targetMT {
			continue
		}
		if cacheKey != "" {
			s.mu.Lock()
			if len(s.resolved) >= maxResolvedCache {
				clear(s.resolved)
			}
			s.resolved[cacheKey] = resolved.TMDBID
			s.mu.Unlock()
		}

		key := fmt.Sprintf("%s:%d", resolved.MediaType, resolved.TMDBID)
		if seenKeys[key] {
			continue
		}
		seenKeys[key] = true
		if s.deniedBefore(ctx, resolved.MediaType, resolved.TMDBID) {
			res.SkippedBlocked++
			continue
		}

		subRes, serr := s.requests.SubmitWorkflow(ctx, who, requests.CreateInput{
			MediaType: resolved.MediaType,
			TMDBID:    resolved.TMDBID,
			Title:     resolved.Title,
			Year:      resolved.Year,
			Notes:     requestNotePrefix + sr.list.Name,
		}, gates)
		if serr != nil {
			switch {
			case errors.Is(serr, requests.ErrAlreadyInLibrary):
				res.SkippedLibrary++
			case errors.Is(serr, requests.ErrDuplicateRequest):
				res.SkippedOpen++
			case errors.Is(serr, requests.ErrGloballyBlocked):
				res.SkippedBlocked++
			case errors.Is(serr, requests.ErrTooManyPending):
				slog.Warn("import list sync reached pending request cap", "list_id", id)
				goto doneLoop
			default:
				slog.Warn("import list item request failed", "list_id", id, "tmdb_id", resolved.TMDBID, "err", serr)
			}
			continue
		}
		res.AddedCount++
		if onSubmit != nil {
			onSubmit(ctx, subRes)
		}
	}

doneLoop:
	if ctx.Err() != nil {
		return recordFailure(ctx.Err())
	}
	saveCtx, cancelSave := newSaveCtx()
	defer cancelSave()
	stamp := nowFn().UTC().Format(time.RFC3339)
	if err := s.db.WriteMain(saveCtx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(saveCtx,
			"UPDATE import_lists SET last_synced_at = ?, last_added_count = ?, last_error = '', updated_at = ? WHERE id = ?",
			stamp, res.AddedCount, stamp, id,
		)
		return e
	}); err != nil {
		slog.Warn("import list sync outcome could not be saved", "list_id", id, "err", err)
	}
	updated, gerr := s.Get(saveCtx, id)
	if gerr == nil {
		res.List = updated
	} else {
		res.List = sr.list
	}
	return res, nil
}

func (s *Service) lookupPrimaryOwner(ctx context.Context) (int64, string, error) {
	var id int64
	var username string
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT id, username FROM users WHERE lower(role) = 'owner' ORDER BY id ASC LIMIT 1",
	).Scan(&id, &username)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, "", ErrNoOwnerAccount
		}
		return 0, "", err
	}
	return id, username, nil
}

func (s *Service) alreadyInLibrary(ctx context.Context, mediaType string, tmdbID int64) bool {
	var one int
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT 1 FROM titles WHERE media_type = ? AND tmdb_id = ? LIMIT 1",
		mediaType, tmdbID,
	).Scan(&one)
	return err == nil
}

func (s *Service) hasOpenRequest(ctx context.Context, mediaType string, tmdbID int64) bool {
	var one int
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT 1 FROM requests WHERE media_type = ? AND tmdb_id = ? AND status IN ('pending', 'approved') LIMIT 1",
		mediaType, tmdbID,
	).Scan(&one)
	return err == nil
}

// resolvedCacheKey identifies a feed entry that needs a TMDB lookup; entries that carry a TMDB ID need none.
func resolvedCacheKey(cand FeedCandidate, mediaType string) string {
	switch {
	case cand.TMDBID > 0:
		return ""
	case cand.IMDbID != "":
		return mediaType + "|imdb|" + cand.IMDbID
	case cand.Title != "":
		return fmt.Sprintf("%s|title|%s|%d", mediaType, strings.ToLower(cand.Title), cand.Year)
	}
	return ""
}

const requestNotePrefix = "Synced from import list: "

// deniedBefore reports whether a request an import list made for this title was denied.
func (s *Service) deniedBefore(ctx context.Context, mediaType string, tmdbID int64) bool {
	var one int
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT 1 FROM requests WHERE media_type = ? AND tmdb_id = ? AND status = 'denied' AND substr(notes, 1, ?) = ? LIMIT 1",
		mediaType, tmdbID, len(requestNotePrefix), requestNotePrefix,
	).Scan(&one)
	return err == nil
}

func (s *Service) resolveCandidate(ctx context.Context, cand FeedCandidate, mediaType string) (*ResolvedMedia, error) {
	if cand.TMDBID > 0 {
		hit, err := s.resolver.LookupByTMDBID(ctx, mediaType, cand.TMDBID)
		if err == nil && hit != nil && hit.TMDBID > 0 && strings.TrimSpace(hit.Title) != "" {
			if hit.MediaType == "" {
				hit.MediaType = mediaType
			}
			return hit, nil
		}
	}
	if cand.IMDbID != "" {
		hit, err := s.resolver.FindByIMDbID(ctx, cand.IMDbID, mediaType)
		if err == nil && hit != nil && hit.TMDBID > 0 {
			if strings.TrimSpace(hit.Title) == "" {
				if full, lerr := s.resolver.LookupByTMDBID(ctx, hit.MediaType, hit.TMDBID); lerr == nil && full != nil {
					return full, nil
				}
			} else {
				return hit, nil
			}
		}
	}
	if strings.TrimSpace(cand.Title) != "" {
		hit, err := s.resolver.SearchByTitleYear(ctx, mediaType, cand.Title, cand.Year)
		if err == nil && hit != nil && hit.TMDBID > 0 {
			if strings.TrimSpace(hit.Title) == "" {
				if full, lerr := s.resolver.LookupByTMDBID(ctx, mediaType, hit.TMDBID); lerr == nil && full != nil {
					return full, nil
				}
			} else {
				if hit.MediaType == "" {
					hit.MediaType = mediaType
				}
				return hit, nil
			}
		}
	}
	return nil, nil
}

// capReader fails closed with ErrFeedTooLarge once more than max bytes have been read.
type capReader struct {
	r   io.Reader
	max int64
	n   int64
}

func newCapReader(r io.Reader, max int64) *capReader {
	return &capReader{r: io.LimitReader(r, max+1), max: max}
}

func (c *capReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n > c.max {
		return n, ErrFeedTooLarge
	}
	return n, err
}

func readCappedMaybeGzip(r io.Reader, maxBytes int64) ([]byte, error) {
	wireCapped := newCapReader(r, maxBytes)
	br := bufio.NewReader(wireCapped)
	magic, _ := br.Peek(2)
	if len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		zr, err := gzip.NewReader(br)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid gzip stream", ErrFeedMalformed)
		}
		defer func() { _ = zr.Close() }()
		return io.ReadAll(newCapReader(zr, maxBytes))
	}
	return io.ReadAll(br)
}

func fetchCappedFeed(ctx context.Context, client *http.Client, rawURL string) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	// Disable Go's automatic transparent gzip so readCappedMaybeGzip enforces the 2 MiB bomb cap on both layers.
	req.Header = http.Header{
		"Accept":          []string{"application/rss+xml, application/atom+xml, application/xml, text/xml, application/json;q=0.9, */*;q=0.1"},
		"Accept-Encoding": []string{"gzip"},
		"User-Agent":      []string{"Vibarr"},
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("feed returned HTTP %d", resp.StatusCode)
	}
	return readCappedMaybeGzip(resp.Body, MaxFeedBytes)
}

// ParseFeed extracts up to MaxFeedEntries candidates from an RSS 2.0, Atom, or JSON list document.
func ParseFeed(raw []byte, kindHint string) ([]FeedCandidate, error) {
	if len(raw) > MaxFeedBytes {
		return nil, ErrFeedTooLarge
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if len(trimmed) == 0 {
		return nil, ErrFeedMalformed
	}
	if trimmed[0] == '[' || trimmed[0] == '{' {
		return parseJSONFeed(trimmed, kindHint)
	}
	if trimmed[0] == '<' {
		return parseXMLFeed(trimmed)
	}
	return nil, ErrFeedMalformed
}

func parseXMLFeed(data []byte) ([]FeedCandidate, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	dec.Entity = xml.HTMLEntity

	var out []FeedCandidate
	depth := 0
	sawRoot := false

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrFeedMalformed, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			if !sawRoot && local == "html" {
				return nil, fmt.Errorf("%w: the address returned a web page instead of a feed", ErrFeedMalformed)
			}
			sawRoot = true
			depth++
			if depth > maxXMLDepth {
				return nil, fmt.Errorf("%w: XML tags nested too deeply", ErrFeedMalformed)
			}
			if (local == "item" || local == "entry") && depth >= 2 {
				cand, cerr := decodeXMLItem(dec, t)
				depth--
				if cerr != nil {
					return nil, cerr
				}
				if cand.TMDBID > 0 || cand.IMDbID != "" || cand.Title != "" {
					out = append(out, cand)
					if len(out) >= MaxFeedEntries {
						return out, nil
					}
				}
			}
		case xml.EndElement:
			if depth > 0 {
				depth--
			}
		}
	}
	if !sawRoot {
		return nil, ErrFeedMalformed
	}
	return out, nil
}

func decodeXMLItem(dec *xml.Decoder, start xml.StartElement) (FeedCandidate, error) {
	var cand FeedCandidate
	var rawTitle, filmTitle, filmYearStr string
	var links []string
	var textBlobs []string

	depth := 1
	consumedBytes := 0

	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return FeedCandidate{}, fmt.Errorf("%w: %v", ErrFeedMalformed, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth > maxXMLDepth {
				return FeedCandidate{}, fmt.Errorf("%w: XML item nested too deeply", ErrFeedMalformed)
			}
			local := strings.ToLower(t.Name.Local)
			space := strings.ToLower(t.Name.Space)
			if local == "link" {
				for _, attr := range t.Attr {
					if strings.EqualFold(attr.Name.Local, "href") && strings.TrimSpace(attr.Value) != "" {
						links = append(links, strings.TrimSpace(attr.Value))
					}
				}
			}
			// Read scalar leaf text for recognized fields while enforcing element size cap.
			if depth == 2 {
				text, innerDepthErr := readElementText(dec, &consumedBytes)
				if innerDepthErr != nil {
					return FeedCandidate{}, innerDepthErr
				}
				depth--
				val := strings.TrimSpace(text)
				if val == "" {
					continue
				}
				switch {
				case local == "movieid" || (strings.Contains(space, "tmdb") && local == "id") || local == "tmdb_id" || local == "tmdbid":
					if id, perr := strconv.ParseInt(val, 10, 64); perr == nil && id > 0 {
						cand.TMDBID = id
						if local == "movieid" && cand.MediaType == "" {
							cand.MediaType = "movie"
						}
					}
				case local == "tvid":
					if id, perr := strconv.ParseInt(val, 10, 64); perr == nil && id > 0 {
						cand.TMDBID = id
						cand.MediaType = "tv"
					}
				case local == "imdb" || local == "imdb_id" || local == "imdbid" || (strings.Contains(space, "imdb") && local == "id"):
					if m := imdbIDRe.FindStringSubmatch(val); len(m) == 2 {
						cand.IMDbID = m[1]
					}
				case local == "filmtitle":
					filmTitle = val
				case local == "filmyear" || local == "year":
					filmYearStr = val
				case local == "title":
					if rawTitle == "" {
						rawTitle = val
					}
				case local == "link" || local == "guid" || local == "id":
					links = append(links, val)
				case local == "description" || local == "summary" || local == "content":
					if len(val) > 4096 {
						val = val[:4096]
					}
					textBlobs = append(textBlobs, val)
				}
			}
		case xml.EndElement:
			depth--
		case xml.CharData:
			consumedBytes += len(t)
			if consumedBytes > maxXMLElementBytes {
				return FeedCandidate{}, ErrFeedTooLarge
			}
		}
	}

	for _, l := range links {
		if cand.IMDbID == "" {
			if m := imdbIDRe.FindStringSubmatch(l); len(m) == 2 {
				cand.IMDbID = m[1]
			}
		}
		if cand.TMDBID == 0 {
			if m := tmdbURLRe.FindStringSubmatch(l); len(m) == 3 {
				if id, err := strconv.ParseInt(m[2], 10, 64); err == nil && id > 0 {
					cand.TMDBID = id
					if cand.MediaType == "" {
						cand.MediaType = m[1]
					}
				}
			}
		}
	}
	for _, blob := range textBlobs {
		if cand.IMDbID == "" {
			if m := imdbIDRe.FindStringSubmatch(blob); len(m) == 2 {
				cand.IMDbID = m[1]
			}
		}
		if cand.TMDBID == 0 {
			if m := tmdbURLRe.FindStringSubmatch(blob); len(m) == 3 {
				if id, err := strconv.ParseInt(m[2], 10, 64); err == nil && id > 0 {
					cand.TMDBID = id
					if cand.MediaType == "" {
						cand.MediaType = m[1]
					}
				}
			}
		}
	}

	if filmTitle != "" {
		cand.Title = sanitizeText(filmTitle, 300)
		if yr, err := strconv.Atoi(filmYearStr); err == nil && yr >= 1888 && yr <= 2100 {
			cand.Year = yr
		}
	} else if rawTitle != "" {
		title, yr := splitFeedTitleAndYear(rawTitle)
		cand.Title = sanitizeText(title, 300)
		if yr > 0 {
			cand.Year = yr
		} else if yr2, err := strconv.Atoi(filmYearStr); err == nil && yr2 >= 1888 && yr2 <= 2100 {
			cand.Year = yr2
		}
	}
	return cand, nil
}

func readElementText(dec *xml.Decoder, consumedBytes *int) (string, error) {
	var b strings.Builder
	subDepth := 1
	for subDepth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrFeedMalformed, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			subDepth++
			if subDepth > maxXMLDepth {
				return "", fmt.Errorf("%w: XML tag nested too deeply", ErrFeedMalformed)
			}
		case xml.EndElement:
			subDepth--
		case xml.CharData:
			*consumedBytes += len(t)
			if *consumedBytes > maxXMLElementBytes {
				return "", ErrFeedTooLarge
			}
			b.Write(t)
		}
	}
	return b.String(), nil
}

func splitFeedTitleAndYear(raw string) (string, int) {
	s := strings.TrimSpace(raw)
	if m := titleParenYear.FindStringSubmatch(s); len(m) == 3 {
		yr, _ := strconv.Atoi(m[2])
		if t := strings.TrimSpace(m[1]); t != "" {
			return t, yr
		}
	}
	if m := letterboxdHead.FindStringSubmatch(s); len(m) == 3 {
		yr, _ := strconv.Atoi(m[2])
		if t := strings.TrimSpace(m[1]); t != "" {
			return t, yr
		}
	}
	return s, 0
}

const (
	maxJSONEntryBytes  = 64 << 10
	maxJSONEntriesRead = 10 * MaxFeedEntries
)

var jsonWrapperKeys = []string{"items", "results", "movies", "shows", "entries"}

var jsonEntryKeys = map[string]bool{
	"ids": true, "movie": true, "show": true,
	"tmdb_id": true, "tmdbId": true, "tmdb": true, "id": true,
	"imdb_id": true, "imdbId": true, "imdb": true,
	"media_type": true, "mediaType": true, "type": true,
	"title": true, "name": true, "original_title": true, "original_name": true,
	"year": true, "release_date": true, "first_air_date": true, "poster_path": true,
}

func parseJSONFeed(data []byte, kindHint string) ([]FeedCandidate, error) {
	if data[0] == '[' {
		return decodeJSONEntries(data, kindHint, "array")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("%w: invalid JSON object", ErrFeedMalformed)
	}
	arrays := make(map[string][]byte, len(jsonWrapperKeys))
	var val json.RawMessage
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: invalid JSON object", ErrFeedMalformed)
		}
		if err := dec.Decode(&val); err != nil {
			return nil, fmt.Errorf("%w: invalid JSON object", ErrFeedMalformed)
		}
		key, _ := keyTok.(string)
		if len(val) == 0 || val[0] != '[' {
			continue
		}
		for _, want := range jsonWrapperKeys {
			if key == want && arrays[key] == nil {
				arrays[key] = append([]byte(nil), val...)
			}
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("%w: invalid JSON object", ErrFeedMalformed)
	}
	for _, key := range jsonWrapperKeys {
		if arr, ok := arrays[key]; ok {
			return decodeJSONEntries(arr, kindHint, key+" array")
		}
	}
	return nil, fmt.Errorf("%w: JSON object missing items or results array", ErrFeedMalformed)
}

// decodeJSONEntries walks an array one entry at a time so a feed of junk values cannot balloon in memory.
func decodeJSONEntries(data []byte, kindHint, label string) ([]FeedCandidate, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("%w: invalid JSON %s", ErrFeedMalformed, label)
	}
	out := []FeedCandidate{}
	var entry json.RawMessage
	for read := 0; dec.More(); read++ {
		if read >= maxJSONEntriesRead {
			return out, nil
		}
		if err := dec.Decode(&entry); err != nil {
			return nil, fmt.Errorf("%w: invalid JSON %s", ErrFeedMalformed, label)
		}
		if len(entry) < 3 || len(entry) > maxJSONEntryBytes || entry[0] != '{' {
			continue
		}
		cand := extractJSONCandidate(decodeJSONEntry(entry, 0), kindHint)
		if cand.TMDBID > 0 || cand.IMDbID != "" || cand.Title != "" {
			out = append(out, cand)
			if len(out) >= MaxFeedEntries {
				return out, nil
			}
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("%w: invalid JSON %s", ErrFeedMalformed, label)
	}
	return out, nil
}

// decodeJSONEntry keeps only the scalar fields the importer reads, plus the ids, movie and show objects.
func decodeJSONEntry(raw []byte, depth int) map[string]any {
	out := map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return out
	}
	var val json.RawMessage
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return out
		}
		if err := dec.Decode(&val); err != nil {
			return out
		}
		key, _ := keyTok.(string)
		if !jsonEntryKeys[key] || len(val) == 0 {
			continue
		}
		switch val[0] {
		case '{':
			if depth < 2 && (key == "ids" || key == "movie" || key == "show") {
				out[key] = decodeJSONEntry(val, depth+1)
			}
		case '[':
		default:
			var scalar any
			if json.Unmarshal(val, &scalar) == nil {
				out[key] = scalar
			}
		}
	}
	return out
}

func extractJSONCandidate(m map[string]any, kindHint string) FeedCandidate {
	// Also handle nested Trakt-style {"movie": {"title": "...", "year": 2024, "ids": {"tmdb": 123, "imdb": "tt..."}}}
	if sub, ok := m["movie"].(map[string]any); ok {
		c := extractJSONCandidateFlat(sub, kindHint)
		if c.MediaType == "" {
			c.MediaType = "movie"
		}
		return c
	}
	if sub, ok := m["show"].(map[string]any); ok {
		c := extractJSONCandidateFlat(sub, kindHint)
		if c.MediaType == "" {
			c.MediaType = "tv"
		}
		return c
	}
	return extractJSONCandidateFlat(m, kindHint)
}

func extractJSONCandidateFlat(m map[string]any, kindHint string) FeedCandidate {
	var c FeedCandidate

	if ids, ok := m["ids"].(map[string]any); ok {
		c.TMDBID = parseAnyPositiveInt64(ids["tmdb"])
		if imdb := parseAnyString(ids["imdb"]); imdbIDRe.MatchString(imdb) {
			c.IMDbID = imdbIDRe.FindString(imdb)
		}
	}

	for _, k := range []string{"tmdb_id", "tmdbId", "tmdb"} {
		if c.TMDBID > 0 {
			break
		}
		if v, ok := m[k]; ok {
			c.TMDBID = parseAnyPositiveInt64(v)
		}
	}
	if c.TMDBID == 0 {
		if idVal, ok := m["id"]; ok {
			_, hasRelease := m["release_date"]
			_, hasAir := m["first_air_date"]
			_, hasPoster := m["poster_path"]
			_, hasMT := m["media_type"]
			if kindHint == "tmdb_json" || hasRelease || hasAir || hasPoster || hasMT {
				c.TMDBID = parseAnyPositiveInt64(idVal)
			}
		}
	}

	for _, k := range []string{"imdb_id", "imdbId", "imdb"} {
		if c.IMDbID != "" {
			break
		}
		if s := parseAnyString(m[k]); s != "" {
			if match := imdbIDRe.FindString(s); match != "" {
				c.IMDbID = match
			}
		}
	}

	for _, k := range []string{"media_type", "mediaType", "type"} {
		if s := strings.ToLower(parseAnyString(m[k])); s != "" {
			switch s {
			case "movie", "film":
				c.MediaType = "movie"
			case "tv", "show", "series":
				c.MediaType = "tv"
			}
			if c.MediaType != "" {
				break
			}
		}
	}

	for _, k := range []string{"title", "name", "original_title", "original_name"} {
		if s := sanitizeText(parseAnyString(m[k]), 300); s != "" {
			c.Title = s
			break
		}
	}

	if yr := int(parseAnyPositiveInt64(m["year"])); yr >= 1888 && yr <= 2100 {
		c.Year = yr
	} else {
		for _, dk := range []string{"release_date", "first_air_date"} {
			ds := parseAnyString(m[dk])
			if len(ds) >= 4 {
				if y, err := strconv.Atoi(ds[:4]); err == nil && y >= 1888 && y <= 2100 {
					c.Year = y
					break
				}
			}
		}
	}
	if c.Title != "" && c.Year == 0 {
		t, y := splitFeedTitleAndYear(c.Title)
		c.Title = t
		c.Year = y
	}
	return c
}

func parseAnyPositiveInt64(v any) int64 {
	switch x := v.(type) {
	case float64:
		if x > 0 && x <= 1e11 {
			return int64(x)
		}
	case json.Number:
		if n, err := x.Int64(); err == nil && n > 0 {
			return n
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil && n > 0 {
			return n
		}
	case int64:
		if x > 0 {
			return x
		}
	case int:
		if x > 0 {
			return int64(x)
		}
	}
	return 0
}

func parseAnyString(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case json.Number:
		return x.String()
	default:
		return ""
	}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

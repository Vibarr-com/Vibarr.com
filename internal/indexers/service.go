package indexers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/movies"
)

type autoHuntOnlyCtxKey struct{}

// WithAutoHuntOnly marks a context as an automated background hunt so indexers opted out of
// automatic background searches (auto_hunt=false) are skipped while staying available for manual search.
func WithAutoHuntOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, autoHuntOnlyCtxKey{}, true)
}

// IsAutoHuntOnly reports whether ctx restricts searches to indexers enabled for automated background hunts.
func IsAutoHuntOnly(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(autoHuntOnlyCtxKey{}).(bool)
	return v
}

// SearchReport counts, across every search made with a context from WithSearchReport, how many indexer
// queries were sent and how many failed, so a caller can tell "nothing found" from "nothing answered".
type SearchReport struct {
	mu         sync.Mutex
	queried    int
	failed     int
	firstError string
}

type searchReportCtxKey struct{}

// WithSearchReport returns a context whose indexer searches are counted in r.
func WithSearchReport(ctx context.Context, r *SearchReport) context.Context {
	return context.WithValue(ctx, searchReportCtxKey{}, r)
}

func searchReportFrom(ctx context.Context) *SearchReport {
	r, _ := ctx.Value(searchReportCtxKey{}).(*SearchReport)
	return r
}

func (r *SearchReport) record(err string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.queried++
	if err != "" {
		r.failed++
		if r.firstError == "" {
			r.firstError = err
		}
	}
}

// AllFailed reports whether at least one indexer was queried and every query failed, with the first
// (already redacted) error.
func (r *SearchReport) AllFailed() (bool, string) {
	if r == nil {
		return false, ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.queried > 0 && r.failed == r.queried, r.firstError
}

type Indexer struct {
	ID                  int64   `json:"id"`
	Name                string  `json:"name"`
	Protocol            string  `json:"protocol"` // newznab | torznab
	BaseURL             string  `json:"base_url"`
	HasAPIKey           bool    `json:"has_api_key"`
	Enabled             bool    `json:"enabled"`
	AutoHunt            bool    `json:"auto_hunt"`
	HealthStatus        string  `json:"health_status"` // healthy | degraded | cooldown | unknown
	ConsecutiveFailures int     `json:"consecutive_failures"`
	CooldownUntil       *string `json:"cooldown_until"`
	LastError           string  `json:"last_error"`
	LastCheckedAt       string  `json:"last_checked_at"`
}

// MarshalJSON never serializes credentials embedded in a stored base_url.
func (ix Indexer) MarshalJSON() ([]byte, error) {
	type plain Indexer
	out := plain(ix)
	if u, err := url.Parse(out.BaseURL); err == nil && u.User != nil {
		u.User = nil
		out.BaseURL = u.String()
	}
	return json.Marshal(out)
}

type AddIndexerInput struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	BaseURL  string `json:"base_url"`
	APIKey   string `json:"api_key"`
	AutoHunt *bool  `json:"auto_hunt,omitempty"`
}

type SearchResult struct {
	IndexerID    int64   `json:"indexer_id"`
	IndexerName  string  `json:"indexer_name"`
	Protocol     string  `json:"protocol"`
	Title        string  `json:"title"`
	Link         string  `json:"link"`
	SizeGB       float64 `json:"size_gb"`
	Seeders      int     `json:"seeders,omitempty"`
	SeedersKnown bool    `json:"seeders_known,omitempty"`
	PublishDate  string  `json:"publish_date"`
}

var (
	indexerNAT64Prefix      = netip.MustParsePrefix("64:ff9b::/96")
	indexerLocalNAT64Prefix = netip.MustParsePrefix("64:ff9b:1::/48")
	indexerSixToFourPrefix  = netip.MustParsePrefix("2002::/16")
	indexerCGNATPrefix      = netip.MustParsePrefix("100.64.0.0/10")
	indexerAWSIMDS6         = netip.MustParseAddr("fd00:ec2::254")
	indexerAzureWireV4      = netip.MustParseAddr("168.63.129.16")
	indexerAlibabaIMDSV4    = netip.MustParseAddr("100.100.100.200")
)

func unwrapIndexerAddr(a netip.Addr) (netip.Addr, bool) {
	a = a.Unmap()
	b := a.As16()
	switch {
	case indexerLocalNAT64Prefix.Contains(a):
		return a, true
	case indexerNAT64Prefix.Contains(a):
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), false
	case indexerSixToFourPrefix.Contains(a):
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), false
	}
	return a, false
}

func isPrivateOrLocalAddr(a netip.Addr) bool {
	u, localNAT64 := unwrapIndexerAddr(a)
	if localNAT64 {
		return true
	}
	return u.IsLoopback() || u.IsPrivate() || u.IsUnspecified() || indexerCGNATPrefix.Contains(u)
}

func isLoopbackIndexerAddr(a netip.Addr) bool {
	u, _ := unwrapIndexerAddr(a)
	return u.IsLoopback()
}

type hostNetClass struct {
	resolved    bool
	anyPrivate  bool
	allPrivate  bool
	anyLoopback bool
	allLoopback bool
}

func classifyIndexerHost(ctx context.Context, host string) hostNetClass {
	host = strings.ToLower(strings.Trim(host, "[]"))
	if host == "" {
		return hostNetClass{}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		priv := isPrivateOrLocalAddr(addr)
		loop := isLoopbackIndexerAddr(addr)
		return hostNetClass{resolved: true, anyPrivate: priv, allPrivate: priv, anyLoopback: loop, allLoopback: loop}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(lookupCtx, "ip", host)
	if err != nil || len(addrs) == 0 {
		return hostNetClass{}
	}
	cls := hostNetClass{resolved: true, allPrivate: true, allLoopback: true}
	for _, a := range addrs {
		if isPrivateOrLocalAddr(a) {
			cls.anyPrivate = true
		} else {
			cls.allPrivate = false
		}
		if isLoopbackIndexerAddr(a) {
			cls.anyLoopback = true
		} else {
			cls.allLoopback = false
		}
	}
	return cls
}

var crossHostSecretQueryKeys = map[string]bool{
	"apikey":   true,
	"api_key":  true,
	"key":      true,
	"token":    true,
	"passkey":  true,
	"secret":   true,
	"password": true,
}

// CheckDialAddress enforces dial-time SSRF protection for self-hosted indexer/app/bridge HTTP clients.
// Loopback (127.0.0.1, ::1) and RFC1918/CGNAT LAN addresses remain allowed so local Prowlarr, Jackett,
// Radarr, and Sonarr instances work seamlessly, while cloud metadata endpoints (169.254.0.0/16,
// fd00:ec2::254, NAT64-mapped 64:ff9b::/96), link-local (fe80::/10), multicast, and unspecified
// addresses (0.0.0.0, ::) are always blocked — even across DNS rebinding or HTTP redirects.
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
		return fmt.Errorf("dial blocked for scoped IPv6 address %s", addr.String())
	}
	if indexerLocalNAT64Prefix.Contains(addr) {
		return fmt.Errorf("dial blocked for local NAT64 address %s", addr.String())
	}
	if indexerNAT64Prefix.Contains(addr) {
		b := addr.As16()
		embedded := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		if embedded.IsLinkLocalUnicast() || embedded.IsLinkLocalMulticast() || embedded.IsMulticast() || embedded.IsUnspecified() || embedded == indexerAzureWireV4 || embedded == indexerAlibabaIMDSV4 {
			return fmt.Errorf("dial blocked for NAT64 forbidden address %s (%s)", addr.String(), embedded.String())
		}
	}
	if indexerSixToFourPrefix.Contains(addr) {
		b := addr.As16()
		embedded := netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})
		if embedded.IsLinkLocalUnicast() || embedded.IsLinkLocalMulticast() || embedded.IsMulticast() || embedded.IsUnspecified() || embedded == indexerAzureWireV4 || embedded == indexerAlibabaIMDSV4 {
			return fmt.Errorf("dial blocked for 6to4 forbidden address %s (%s)", addr.String(), embedded.String())
		}
	}
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return fmt.Errorf("dial blocked for forbidden address %s", addr.String())
	}
	if addr == indexerAWSIMDS6 || addr == indexerAzureWireV4 || addr == indexerAlibabaIMDSV4 {
		return fmt.Errorf("dial blocked for metadata address %s", addr.String())
	}
	return nil
}

type indexerDialScopeKey struct{}
type indexerOriginClassKey struct{}

type indexerDialScope struct {
	blockPrivate  bool
	blockLoopback bool
}

func checkRedirectDialAddress(address string, scope indexerDialScope) error {
	if err := CheckDialAddress(address); err != nil {
		return err
	}
	if !scope.blockPrivate && !scope.blockLoopback {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return fmt.Errorf("invalid dial IP %q", host)
	}
	if scope.blockPrivate && isPrivateOrLocalAddr(addr) {
		return fmt.Errorf("dial blocked for non-public address %s", addr.String())
	}
	if scope.blockLoopback && isLoopbackIndexerAddr(addr) {
		return fmt.Errorf("dial blocked for loopback address %s", addr.String())
	}
	return nil
}

func newIndexerHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	// Disable environment proxies so HTTP_PROXY/HTTPS_PROXY cannot bypass dial-time SSRF checks.
	tr.Proxy = nil
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		scope, _ := ctx.Value(indexerDialScopeKey{}).(indexerDialScope)
		d := &net.Dialer{
			Timeout:   8 * time.Second,
			KeepAlive: 30 * time.Second,
			Control: func(network, addr string, c syscall.RawConn) error {
				return checkRedirectDialAddress(addr, scope)
			},
		}
		return d.DialContext(ctx, network, address)
	}
	return &http.Client{
		Timeout:   12 * time.Second,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			scheme := strings.ToLower(req.URL.Scheme)
			if scheme != "http" && scheme != "https" {
				return fmt.Errorf("blocked redirect to unsupported scheme %q", req.URL.Scheme)
			}
			if len(via) > 0 {
				prev := via[len(via)-1]
				if strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
					return errors.New("refused https-to-http redirect downgrade")
				}
				origCls, hasOrig := req.Context().Value(indexerOriginClassKey{}).(hostNetClass)
				if !hasOrig {
					origCls = classifyIndexerHost(req.Context(), via[0].URL.Hostname())
				}
				if !strings.EqualFold(req.URL.Hostname(), via[0].URL.Hostname()) {
					nextCls := classifyIndexerHost(req.Context(), req.URL.Hostname())
					if !origCls.allPrivate && nextCls.anyPrivate {
						return errors.New("blocked redirect from public indexer to private/local address")
					}
					if !origCls.allLoopback && nextCls.anyLoopback {
						return errors.New("blocked redirect from non-loopback indexer to loopback address")
					}
				}
				// Always enforce private/loopback restrictions at connect() time on redirects (including
				// same-hostname redirects) so DNS rebinding cannot reach internal hosts.
				scope := indexerDialScope{
					blockPrivate:  !origCls.allPrivate,
					blockLoopback: !origCls.allLoopback,
				}
				*req = *req.WithContext(context.WithValue(req.Context(), indexerDialScopeKey{}, scope))
				if !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
					// Strip sensitive query parameters, Referer (which carries the previous full URL
					// including ?apikey=), and auth headers on cross-host redirects.
					q := req.URL.Query()
					changed := false
					for k := range q {
						if crossHostSecretQueryKeys[strings.ToLower(k)] {
							q.Del(k)
							changed = true
						}
					}
					if changed {
						req.URL.RawQuery = q.Encode()
					}
					req.Header.Del("Referer")
					req.Header.Del("X-Api-Key")
					req.Header.Del("Authorization")
					req.Header.Del("Cookie")
				}
			}
			return nil
		},
	}
}

const defaultIndexerMinPace = 250 * time.Millisecond

var errIndexerBusy = errors.New("indexer is busy with other searches, try again in a moment")

type Service struct {
	db          *db.Manager
	ledger      *movies.Service
	client      *http.Client
	paceMu      sync.Mutex
	nextAllowed map[int64]time.Time
	minPace     time.Duration
}

func NewService(dbm *db.Manager, ledger *movies.Service) *Service {
	return &Service{
		db:          dbm,
		ledger:      ledger,
		client:      newIndexerHTTPClient(),
		nextAllowed: make(map[int64]time.Time),
		minPace:     defaultIndexerMinPace,
	}
}

// waitIndexerPace enforces a polite minimum gap between consecutive outbound queries to the same
// indexer ID so rapid back-to-back searches do not trigger indexer 429 bans.
// The first query to any indexer proceeds immediately (0ms delay), and waiting respects ctx cancellation.
func (s *Service) waitIndexerPace(ctx context.Context, indexerID int64) error {
	if indexerID <= 0 || s.minPace <= 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.paceMu.Lock()
	if s.nextAllowed == nil {
		s.nextAllowed = make(map[int64]time.Time)
	}
	now := time.Now()
	slot := s.nextAllowed[indexerID]
	var wait time.Duration
	if slot.After(now) {
		// A caller that cannot reach its turn before its deadline takes no turn at all,
		// so searches that give up never pile up behind the indexer.
		if dl, ok := ctx.Deadline(); ok && slot.After(dl) {
			s.paceMu.Unlock()
			return errIndexerBusy
		}
		wait = slot.Sub(now)
		s.nextAllowed[indexerID] = slot.Add(s.minPace)
	} else {
		s.nextAllowed[indexerID] = now.Add(s.minPace)
	}
	reserved := s.nextAllowed[indexerID]
	s.paceMu.Unlock()

	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		s.paceMu.Lock()
		if s.nextAllowed[indexerID].Equal(reserved) {
			s.nextAllowed[indexerID] = slot
		}
		s.paceMu.Unlock()
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *Service) List(ctx context.Context) ([]Indexer, error) {
	rows, err := s.db.ReadMain().QueryContext(
		ctx,
		"SELECT id, name, protocol, base_url, api_key, enabled, auto_hunt, health_status, consecutive_failures, cooldown_until, last_error, last_checked_at "+
			"FROM indexers ORDER BY id ASC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Indexer{}
	for rows.Next() {
		var ix Indexer
		var apiKey string
		var enabled, autoHunt int
		var cd sql.NullString
		if err := rows.Scan(&ix.ID, &ix.Name, &ix.Protocol, &ix.BaseURL, &apiKey, &enabled, &autoHunt, &ix.HealthStatus, &ix.ConsecutiveFailures, &cd, &ix.LastError, &ix.LastCheckedAt); err != nil {
			return nil, err
		}
		ix.HasAPIKey = apiKey != ""
		ix.Enabled = enabled != 0
		ix.AutoHunt = autoHunt != 0
		if cd.Valid {
			ix.CooldownUntil = &cd.String
		}
		out = append(out, ix)
	}
	return out, rows.Err()
}

// ErrDuplicateIndexer is returned when adding an indexer whose normalized base_url already exists.
var ErrDuplicateIndexer = errors.New("an indexer with that base_url is already configured")

const maxFeedBytes = 4 << 20

// errFeedTooLarge is a size limit on our side, not an indexer fault, so it never counts toward cooldown.
var errFeedTooLarge = errors.New("feed larger than 4 MB; results from this indexer were skipped")

// errFeedPartlyRead comes with the releases that were read; it is a note, not a failure.
var errFeedPartlyRead = errors.New("feed larger than 4 MB; only the releases in its first 4 MB were read")

type PatchIndexerInput struct {
	Name     *string `json:"name,omitempty"`
	Protocol *string `json:"protocol,omitempty"`
	BaseURL  *string `json:"base_url,omitempty"`
	APIKey   *string `json:"api_key,omitempty"`
	Enabled  *bool   `json:"enabled,omitempty"`
	AutoHunt *bool   `json:"auto_hunt,omitempty"`
}

func sanitizeIndexerErr(err error, secret string) string {
	if err == nil {
		return ""
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return redactSecret(ue.Err.Error(), secret)
	}
	return redactSecret(err.Error(), secret)
}

// ensureIndexerScheme adds https:// for public domains or http:// for local/LAN/Docker hosts
// when the user omits the scheme (e.g. "api.nzbgeek.info" or "prowlarr:9696/1").
// Explicit non-http(s) schemes like ftp:// are preserved so validation still rejects them.
func ensureIndexerScheme(raw string) string {
	if raw == "" || strings.Contains(raw, "://") {
		return raw
	}
	// Reject scheme-like prefixes such as "javascript:..." or "file:..." where there is no host:port.
	if colon := strings.IndexByte(raw, ':'); colon > 0 {
		prefix := raw[:colon]
		rest := raw[colon+1:]
		slashIdx := strings.IndexByte(rest, '/')
		portPart := rest
		if slashIdx >= 0 {
			portPart = rest[:slashIdx]
		}
		allDigits := len(portPart) > 0
		for i := 0; i < len(portPart); i++ {
			if portPart[i] < '0' || portPart[i] > '9' {
				allDigits = false
				break
			}
		}
		if !allDigits && !strings.HasPrefix(prefix, "[") {
			return raw
		}
	}
	hostPart := raw
	if idx := strings.IndexAny(hostPart, "/?#"); idx >= 0 {
		hostPart = hostPart[:idx]
	}
	host := hostPart
	if h, _, err := net.SplitHostPort(hostPart); err == nil {
		host = h
	}
	lowHost := strings.ToLower(strings.Trim(host, "[]"))
	if lowHost == "localhost" || net.ParseIP(lowHost) != nil || !strings.Contains(lowHost, ".") || strings.HasSuffix(lowHost, ".local") || strings.HasSuffix(lowHost, ".lan") || strings.HasSuffix(lowHost, ".internal") {
		return "http://" + raw
	}
	return "https://" + raw
}

// normalizeIndexerURL cleans pasted Newznab/Torznab/Prowlarr feed URLs:
// auto-prefixes http/https when omitted, strips embedded query strings (?t=caps&apikey=...)
// and fragments so API keys are never persisted inside base_url, auto-extracting apikey when rawKey is blank.
func normalizeIndexerURL(rawBase, rawKey string) (string, string, error) {
	b := ensureIndexerScheme(strings.TrimSpace(rawBase))
	key := strings.TrimSpace(rawKey)
	u, err := url.Parse(b)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", errors.New("base_url must be a valid http/https URL")
	}
	// base_url is stored and listed as plain text, so it may not carry user:password@.
	if u.User != nil {
		return "", "", errors.New("base_url must not contain a username or password; use the API key field")
	}
	if q := u.Query(); len(q) > 0 {
		if key == "" {
			if extracted := strings.TrimSpace(q.Get("apikey")); extracted != "" {
				key = extracted
			}
		}
		u.RawQuery = ""
	}
	u.Fragment = ""
	u.Path = strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(strings.ToLower(u.Path), "/api") {
		u.Path = strings.TrimRight(u.Path[:len(u.Path)-4], "/")
	}
	cleanBase := strings.TrimRight(u.String(), "/")
	return cleanBase, key, nil
}

// normalizeIndexerProtocol returns the stored protocol name for what the caller sent. The
// everyday words for the two kinds of indexer are accepted; anything else is an error, so a
// Usenet indexer is never saved as a torrent one by mistake.
func normalizeIndexerProtocol(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "newznab", "usenet":
		return "newznab", nil
	case "torznab", "torrent":
		return "torznab", nil
	default:
		return "", errors.New("protocol must be newznab (Usenet) or torznab (torrent)")
	}
}

func (s *Service) Add(ctx context.Context, in AddIndexerInput) (Indexer, error) {
	name := strings.TrimSpace(in.Name)
	proto, err := normalizeIndexerProtocol(in.Protocol)
	if err != nil {
		return Indexer{}, err
	}
	if name == "" || strings.TrimSpace(in.BaseURL) == "" {
		return Indexer{}, errors.New("name and base_url are required")
	}
	baseURL, apiKey, err := normalizeIndexerURL(in.BaseURL, in.APIKey)
	if err != nil {
		return Indexer{}, err
	}

	var existingID int64
	if err := s.db.Main.QueryRowContext(
		ctx,
		"SELECT id FROM indexers WHERE lower(rtrim(base_url, '/')) = lower(?)",
		baseURL,
	).Scan(&existingID); err == nil && existingID > 0 {
		return Indexer{}, ErrDuplicateIndexer
	}

	autoHunt := true
	if in.AutoHunt != nil {
		autoHunt = *in.AutoHunt
	}
	ahInt := 0
	if autoHunt {
		ahInt = 1
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	var id int64
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(
			ctx,
			"INSERT INTO indexers (name, protocol, base_url, api_key, enabled, auto_hunt, health_status, created_at, updated_at) "+
				"VALUES (?, ?, ?, ?, 1, ?, 'unknown', ?, ?) RETURNING id",
			name, proto, baseURL, s.db.EncryptSecret("indexers.api_key", apiKey), ahInt, now, now,
		).Scan(&id)
	})
	if err != nil {
		return Indexer{}, err
	}
	return Indexer{
		ID:           id,
		Name:         name,
		Protocol:     proto,
		BaseURL:      baseURL,
		HasAPIKey:    apiKey != "",
		Enabled:      true,
		AutoHunt:     autoHunt,
		HealthStatus: "unknown",
	}, nil
}

// Patch updates an existing indexer. An omitted or blank api_key preserves the stored secret.
func effectiveIndexerPort(u *url.URL) string {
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

// indexerEndpointRequiresKeyClear reports whether an indexer URL change must clear its saved API key
// unless explicitly replaced: any host change, port change (except default-port http -> https upgrade),
// or https -> http downgrade.
func indexerEndpointRequiresKeyClear(curURL, nextURL string) bool {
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
	if !defaultHTTPToHTTPS && effectiveIndexerPort(u1) != effectiveIndexerPort(u2) {
		return true
	}
	return false
}

func (s *Service) Patch(ctx context.Context, id int64, in PatchIndexerInput) (Indexer, error) {
	cur, curKey, err := s.getWithKey(ctx, id)
	if err != nil {
		return Indexer{}, err
	}
	name := cur.Name
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
		if name == "" {
			return Indexer{}, errors.New("name cannot be empty")
		}
	}
	proto := cur.Protocol
	if in.Protocol != nil {
		p, err := normalizeIndexerProtocol(*in.Protocol)
		if err != nil {
			return Indexer{}, err
		}
		proto = p
	}
	baseURL := cur.BaseURL
	apiKey := curKey
	keyReplaced := false
	if in.APIKey != nil && strings.TrimSpace(*in.APIKey) != "" {
		apiKey = strings.TrimSpace(*in.APIKey)
		keyReplaced = true
	}
	clearKey := false
	if in.BaseURL != nil {
		normBase, extractedKey, uerr := normalizeIndexerURL(*in.BaseURL, "")
		if uerr != nil {
			return Indexer{}, uerr
		}
		var dupID int64
		if err := s.db.Main.QueryRowContext(
			ctx,
			"SELECT id FROM indexers WHERE id != ? AND lower(rtrim(base_url, '/')) = lower(?)",
			id, normBase,
		).Scan(&dupID); err == nil && dupID > 0 {
			return Indexer{}, ErrDuplicateIndexer
		}
		baseURL = normBase
		if extractedKey != "" && !keyReplaced {
			apiKey = extractedKey
			keyReplaced = true
		}
		// Never carry a saved API key across host, port, or TLS-downgrade changes without replacement.
		if !keyReplaced && indexerEndpointRequiresKeyClear(cur.BaseURL, baseURL) {
			apiKey = ""
			clearKey = true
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
	autoHunt := cur.AutoHunt
	if in.AutoHunt != nil {
		autoHunt = *in.AutoHunt
	}
	ahInt := 0
	if autoHunt {
		ahInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	resetHealth := baseURL != cur.BaseURL || apiKey != curKey || clearKey
	// An unchanged key on the same host keeps its stored value as is, so a key the vault cannot read is never
	// replaced by an empty one just because another field was edited.
	var encKey any
	if clearKey {
		encKey = ""
	} else if apiKey != curKey {
		encKey = s.db.EncryptSecret("indexers.api_key", apiKey)
	}
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if resetHealth {
			_, e := tx.ExecContext(
				ctx,
				"UPDATE indexers SET name = ?, protocol = ?, base_url = ?, api_key = COALESCE(?, api_key), enabled = ?, auto_hunt = ?, health_status = 'unknown', consecutive_failures = 0, cooldown_until = NULL, last_error = '', updated_at = ? WHERE id = ?",
				name, proto, baseURL, encKey, enInt, ahInt, now, id,
			)
			return e
		}
		_, e := tx.ExecContext(
			ctx,
			"UPDATE indexers SET name = ?, protocol = ?, base_url = ?, api_key = COALESCE(?, api_key), enabled = ?, auto_hunt = ?, updated_at = ? WHERE id = ?",
			name, proto, baseURL, encKey, enInt, ahInt, now, id,
		)
		return e
	})
	if err != nil {
		return Indexer{}, err
	}
	updated, _, err := s.getWithKey(ctx, id)
	return updated, err
}

func (s *Service) Delete(ctx context.Context, id int64) error {
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM indexers WHERE id = ?", id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
	if err == nil {
		s.paceMu.Lock()
		delete(s.nextAllowed, id)
		s.paceMu.Unlock()
	}
	return err
}

// Test probes an indexer's /api?t=caps endpoint (including Newznab/Torznab XML <error> checks)
// and updates its smart circuit-breaker health without ever storing API secrets in last_error.
func (s *Service) Test(ctx context.Context, id int64) (Indexer, error) {
	rec, apiKey, err := s.getWithKey(ctx, id)
	if err != nil {
		return Indexer{}, err
	}
	res, err := s.TestFeed(ctx, rec.Protocol, rec.BaseURL, apiKey)
	if err != nil {
		return s.recordFailure(ctx, id, sanitizeIndexerErr(err, apiKey), apiKey)
	}
	if !res.OK {
		if res.RetryAfter > 0 {
			return s.recordRateLimit(ctx, id, res.Detail, apiKey, res.RetryAfter)
		}
		return s.recordFailure(ctx, id, res.Detail, apiKey)
	}
	return s.recordSuccess(ctx, id)
}

const indexerTimeFormat = "2006-01-02T15:04:05.000000000Z"

func isCooldownActive(raw string, now time.Time) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return false
	}
	return t.After(now)
}

// EnabledCount returns the number of enabled indexers not currently in cooldown.
// When ctx is marked WithAutoHuntOnly, only indexers with auto_hunt = 1 are counted.
func (s *Service) EnabledCount(ctx context.Context) (totalEnabled int, healthy int, err error) {
	now := time.Now().UTC()
	q := "SELECT cooldown_until FROM indexers WHERE enabled = 1"
	if IsAutoHuntOnly(ctx) {
		q = "SELECT cooldown_until FROM indexers WHERE enabled = 1 AND auto_hunt = 1"
	}
	rows, err := s.db.Main.QueryContext(ctx, q)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var cd sql.NullString
		if err := rows.Scan(&cd); err != nil {
			return 0, 0, err
		}
		totalEnabled++
		if !cd.Valid || !isCooldownActive(cd.String, now) {
			healthy++
		}
	}
	return totalEnabled, healthy, rows.Err()
}

// SearchAll queries all enabled indexers (skipping only those in short 2-min cooldown) and ranks via Decision Engine.
func (s *Service) SearchAll(ctx context.Context, query string, profileID string) ([]SearchResult, []decision.DecisionVerdict, error) {
	return s.SearchAllCats(ctx, query, nil, profileID)
}

// SearchAllCats queries enabled indexers with optional Newznab/Torznab category IDs (e.g. 5000, 5060 for Sports).
func (s *Service) SearchAllCats(ctx context.Context, query string, cats []int, profileID string) ([]SearchResult, []decision.DecisionVerdict, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil, errors.New("query is required")
	}
	return s.searchAllParams(ctx, map[string]string{"t": "search", "q": query}, cats, profileID)
}

// SearchMovieByTMDB queries enabled indexers using structured Newznab/Torznab movie ID search
// (t=movie&tmdbid=<id>&cat=2000), returning higher-accuracy matches for short/foreign/remake titles.
func (s *Service) SearchMovieByTMDB(ctx context.Context, tmdbID int64, profileID string) ([]SearchResult, []decision.DecisionVerdict, error) {
	if tmdbID <= 0 {
		return nil, nil, errors.New("tmdb_id must be positive")
	}
	return s.searchAllParams(ctx, map[string]string{"t": "movie", "tmdbid": strconv.FormatInt(tmdbID, 10)}, []int{2000}, profileID)
}

// SearchTVByTMDB queries enabled indexers using structured Newznab/Torznab TV ID search
// (t=tvsearch&tmdbid=<id>&season=<S>&ep=<E>&cat=5000). Passing episode <= 0 queries the whole season.
func (s *Service) SearchTVByTMDB(ctx context.Context, tmdbID int64, season, episode int, profileID string) ([]SearchResult, []decision.DecisionVerdict, error) {
	if tmdbID <= 0 {
		return nil, nil, errors.New("tmdb_id must be positive")
	}
	params := map[string]string{
		"t":      "tvsearch",
		"tmdbid": strconv.FormatInt(tmdbID, 10),
	}
	if season > 0 {
		params["season"] = strconv.Itoa(season)
	}
	if episode > 0 {
		params["ep"] = strconv.Itoa(episode)
	}
	return s.searchAllParams(ctx, params, []int{5000}, profileID)
}

func (s *Service) searchAllParams(ctx context.Context, params map[string]string, cats []int, profileID string) ([]SearchResult, []decision.DecisionVerdict, error) {
	q := "SELECT id, name, protocol, base_url, api_key, cooldown_until FROM indexers WHERE enabled = 1"
	if IsAutoHuntOnly(ctx) {
		q = "SELECT id, name, protocol, base_url, api_key, cooldown_until FROM indexers WHERE enabled = 1 AND auto_hunt = 1"
	}
	rows, err := s.db.Main.QueryContext(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	type target struct {
		id       int64
		name     string
		proto    string
		baseURL  string
		apiKey   string
		cooldown string
	}
	var targets []target
	for rows.Next() {
		var t target
		var cd sql.NullString
		if err := rows.Scan(&t.id, &t.name, &t.proto, &t.baseURL, &t.apiKey, &cd); err != nil {
			return nil, nil, err
		}
		t.apiKey = s.db.MustDecryptSecret("indexers.api_key", t.apiKey)
		if cd.Valid {
			t.cooldown = cd.String
		}
		targets = append(targets, t)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	now := time.Now().UTC()
	active := make([]target, 0, len(targets))
	for _, t := range targets {
		if isCooldownActive(t.cooldown, now) {
			continue
		}
		active = append(active, t)
	}

	report := searchReportFrom(ctx)
	perTarget := make([][]SearchResult, len(active))
	statOutcomes := make([]queryStatOutcome, len(active))
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i, t := range active {
		wg.Add(1)
		go func(idx int, tgt target) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			qStart := time.Now()
			items, retryAfter, qerr := s.queryOne(ctx, tgt.id, tgt.name, tgt.proto, tgt.baseURL, tgt.apiKey, params, cats)
			elapsedMS := max(time.Since(qStart).Milliseconds(), 0)
			if qerr != nil {
				// Never penalize a healthy indexer when the parent search context was cancelled/timed out.
				if ctx.Err() != nil {
					report.record(tgt.name + ": search timed out")
					return
				}
				if errors.Is(qerr, errIndexerBusy) {
					report.record(tgt.name + ": " + qerr.Error())
					return
				}
				if errors.Is(qerr, errFeedPartlyRead) {
					report.record("")
					s.recordLastError(ctx, tgt.id, qerr.Error())
					perTarget[idx] = items
					statOutcomes[idx] = queryStatOutcome{indexerID: tgt.id, elapsedMS: elapsedMS, failed: false, counted: true}
					return
				}
				statOutcomes[idx] = queryStatOutcome{indexerID: tgt.id, elapsedMS: elapsedMS, failed: true, counted: true}
				report.record(tgt.name + ": " + sanitizeIndexerErr(qerr, tgt.apiKey))
				if errors.Is(qerr, errFeedTooLarge) {
					s.recordLastError(ctx, tgt.id, qerr.Error())
					return
				}
				if retryAfter > 0 {
					_, _ = s.recordRateLimit(ctx, tgt.id, sanitizeIndexerErr(qerr, tgt.apiKey), tgt.apiKey, retryAfter)
				} else {
					_, _ = s.recordFailure(ctx, tgt.id, sanitizeIndexerErr(qerr, tgt.apiKey), tgt.apiKey)
				}
				return
			}
			report.record("")
			_, _ = s.recordSearchSuccess(ctx, tgt.id)
			perTarget[idx] = items
			statOutcomes[idx] = queryStatOutcome{indexerID: tgt.id, elapsedMS: elapsedMS, failed: false, counted: true}
		}(i, t)
	}
	wg.Wait()
	if ctx.Err() == nil {
		recordQueryOutcomesBatch(ctx, s.db, statOutcomes)
	}

	results := []SearchResult{}
	candidates := []decision.CandidateInput{}
	for _, items := range perTarget {
		for _, it := range items {
			results = append(results, it)
			candidates = append(candidates, decision.CandidateInput{Title: it.Title, SizeGB: it.SizeGB, Protocol: it.Protocol})
		}
	}

	prof, err := decision.ResolveOrStrict(ctx, s.db, profileID, decision.DefaultProfileID)
	if err != nil {
		return nil, nil, err
	}
	verdicts := decision.Rank(candidates, prof)
	return results, verdicts, nil
}

type rssAttr struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

const maxFeedItems = 1000

type rssFeedItem struct {
	Title     string `xml:"title"`
	Link      string `xml:"link"`
	PubDate   string `xml:"pubDate"`
	Size      string `xml:"size"`
	Enclosure struct {
		URL    string `xml:"url,attr"`
		Length string `xml:"length,attr"`
		Type   string `xml:"type,attr"`
	} `xml:"enclosure"`
	Attrs []rssAttr `xml:"attr"`
}

type rssChannel struct {
	Items []rssFeedItem
}

func (c *rssChannel) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	for {
		tok, err := d.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if strings.EqualFold(t.Name.Local, "item") {
				if len(c.Items) >= maxFeedItems {
					if err := d.Skip(); err != nil {
						return err
					}
					continue
				}
				var it rssFeedItem
				if err := d.DecodeElement(&it, &t); err != nil {
					return err
				}
				c.Items = append(c.Items, it)
			} else if err := d.Skip(); err != nil {
				return err
			}
		case xml.EndElement:
			if t.Name == start.Name {
				return nil
			}
		}
	}
}

type rssFeed struct {
	XMLName xml.Name
	Channel rssChannel `xml:"channel"`
}

func parseRetryAfter(h string) time.Duration {
	const minWait, maxWait = 2 * time.Minute, time.Hour
	clamp := func(d time.Duration) time.Duration {
		if d < minWait {
			return minWait
		}
		if d > maxWait {
			return maxWait
		}
		return d
	}
	s := strings.TrimSpace(h)
	if s == "" {
		return minWait
	}
	if secs, err := strconv.ParseInt(s, 10, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		// Compare in seconds before converting: time.Duration(secs)*time.Second silently overflows
		// int64 for absurd values (e.g. 18446745074 wraps to ~16m40s instead of clamping to 1h).
		if secs <= 0 {
			return minWait
		}
		if secs >= int64(maxWait/time.Second) {
			return maxWait
		}
		return clamp(time.Duration(secs) * time.Second)
	}
	if fsecs, err := strconv.ParseFloat(s, 64); err == nil && fsecs > 0 {
		if fsecs >= float64(maxWait/time.Second) {
			return maxWait
		}
		return clamp(time.Duration(fsecs * float64(time.Second)))
	}
	if when, err := http.ParseTime(s); err == nil {
		return clamp(time.Until(when))
	}
	return minWait
}

// rateLimitWait gives the back-off for an HTTP 429 answer and the indexer's own explanation, if any.
// Without a Retry-After header, a daily request or download limit (error 500/501) waits an hour
// instead of being asked again every two minutes.
func rateLimitWait(retryAfter string, body []byte) (time.Duration, string) {
	var errXML struct {
		XMLName     xml.Name `xml:"error"`
		Code        string   `xml:"code,attr"`
		Description string   `xml:"description,attr"`
	}
	code, desc := "", ""
	if unmarshalFeedXML(body, &errXML) == nil && errXML.XMLName.Local == "error" {
		code = strings.TrimSpace(errXML.Code)
		desc = strings.TrimSpace(errXML.Description)
	}
	wait := parseRetryAfter(retryAfter)
	if strings.TrimSpace(retryAfter) == "" && (code == "500" || code == "501") {
		wait = time.Hour
	}
	return wait, desc
}

// windows1252High maps bytes 0x80-0x9F of Windows-1252 to Unicode; all other bytes are identical to Latin-1.
var windows1252High = [32]rune{
	0x20AC, 0xFFFD, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021, 0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0xFFFD, 0x017D, 0xFFFD,
	0xFFFD, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, 0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0xFFFD, 0x017E, 0x0178,
}

// xmlCharsetReader lets encoding/xml read feeds that declare a single-byte Western charset
// (older Newznab installs emit encoding="ISO-8859-1"); without it every such feed fails to decode.
func xmlCharsetReader(label string, in io.Reader) (io.Reader, error) {
	var cp1252 bool
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "iso-8859-1", "iso8859-1", "iso_8859-1", "latin1", "latin-1", "l1", "us-ascii", "ascii":
	case "windows-1252", "cp1252", "x-cp1252":
		cp1252 = true
	default:
		return nil, fmt.Errorf("unsupported XML charset %q", label)
	}
	raw, err := io.ReadAll(in)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.Grow(len(raw) + len(raw)/8)
	for _, c := range raw {
		if cp1252 && c >= 0x80 && c <= 0x9F {
			b.WriteRune(windows1252High[c-0x80])
			continue
		}
		b.WriteRune(rune(c))
	}
	return strings.NewReader(b.String()), nil
}

// stripIllegalXMLControlBytes removes UTF-8 BOM and bytes forbidden in XML 1.0 (< 0x20 except
// \t, \n, \r) that older Newznab/Torznab indexers occasionally emit inside NFO/title text.
// Zero allocations on clean feeds.
func stripIllegalXMLControlBytes(raw []byte) []byte {
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	dirty := false
	for _, b := range raw {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' {
			dirty = true
			break
		}
	}
	if !dirty {
		return raw
	}
	out := make([]byte, 0, len(raw))
	for _, b := range raw {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' {
			continue
		}
		out = append(out, b)
	}
	return out
}

// unmarshalFeedXML is xml.Unmarshal with charset support, XML 1.0 control-byte stripping,
// and HTML entity decoding (&nbsp;, &mdash;, &eacute;, etc.) for real-world indexer feeds.
func unmarshalFeedXML(raw []byte, v any) error {
	clean := stripIllegalXMLControlBytes(raw)
	dec := xml.NewDecoder(bytes.NewReader(clean))
	dec.CharsetReader = xmlCharsetReader
	dec.Entity = xml.HTMLEntity
	return dec.Decode(v)
}

// unmarshalSloppyFeedXML reads a feed that is not well-formed XML. What was read before an
// error stays in v, so the caller decides whether that is enough.
func unmarshalSloppyFeedXML(raw []byte, v any) error {
	dec := xml.NewDecoder(bytes.NewReader(stripIllegalXMLControlBytes(raw)))
	dec.CharsetReader = xmlCharsetReader
	dec.Entity = xml.HTMLEntity
	dec.Strict = false
	return dec.Decode(v)
}

// resolveFeedLink resolves relative download links (e.g. "/getnzb/123" from reverse-proxied
// Prowlarr/Jackett/Newznab feeds) against the indexer base URL while leaving absolute http(s)/magnet links intact.
func resolveFeedLink(base *url.URL, raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "magnet:") || strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		return s
	}
	if base == nil {
		return s
	}
	ref, err := url.Parse(s)
	if err != nil {
		return s
	}
	// Only resolve scheme-less relative paths (never accept javascript:, file:, etc.).
	if ref.Scheme != "" {
		return ""
	}
	// Strip query string, fragment, and userinfo from base before resolving so a relative link
	// like "#item" cannot inherit ?apikey=... from the search request URL.
	cleanBase := *base
	cleanBase.RawQuery = ""
	cleanBase.Fragment = ""
	cleanBase.User = nil
	return cleanBase.ResolveReference(ref).String()
}

// looksLikeHTML reports whether a body is an HTML page (login/proxy/Cloudflare page) rather than a feed.
func looksLikeHTML(contentType string, raw []byte) bool {
	if strings.Contains(strings.ToLower(contentType), "text/html") {
		return true
	}
	head := raw
	if len(head) > 512 {
		head = head[:512]
	}
	h := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(string(head), "\ufeff")))
	return strings.HasPrefix(h, "<!doctype html") || strings.HasPrefix(h, "<html")
}

// isCloudflareChallenge detects Cloudflare / anti-bot interstitials on HTTP 403/503/200 responses
// so Vibarr surfaces actionable guidance instead of falsely blaming the user's API key.
func isCloudflareChallenge(resp *http.Response, raw []byte) bool {
	if resp != nil {
		if strings.EqualFold(strings.TrimSpace(resp.Header.Get("Cf-Mitigated")), "challenge") {
			return true
		}
	}
	sample := raw
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	low := strings.ToLower(string(sample))
	if strings.Contains(low, "cf-browser-verification") ||
		strings.Contains(low, "cdn-cgi/challenge-platform") ||
		strings.Contains(low, "ddos-guard") {
		return true
	}
	if resp != nil && strings.Contains(strings.ToLower(resp.Header.Get("Server")), "cloudflare") {
		if strings.Contains(low, "just a moment") || strings.Contains(low, "attention required") || strings.Contains(low, "checking your browser") {
			return true
		}
	}
	return false
}

const (
	htmlInsteadOfFeedHint = "indexer returned an HTML page instead of Newznab/Torznab XML — check the base URL/API path (login page, reverse proxy or Cloudflare challenge?)"
	indexerUserAgent      = "Vibarr/1.0 (+https://vibarr.com)"
	indexerAcceptHeader   = "application/rss+xml, application/xml, text/xml;q=0.9, */*;q=0.5"
)

// isTransientConnReset reports whether an HTTP client error looks like a dropped idle keep-alive
// or HTTP/2 stream reset (common behind reverse proxies/CDNs) where one fresh-connection retry is safe.
// Never retries timeouts, DNS failures, TLS errors, or cancelled contexts.
func isTransientConnReset(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	msgErr := err
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		msgErr = ue.Err
	}
	low := strings.ToLower(msgErr.Error())
	for _, tok := range []string{
		"connection reset",
		"broken pipe",
		"http2: client connection lost",
		"stream error:",
		"goaway",
		"server closed idle connection",
		"unexpected eof",
		"eof",
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func (s *Service) doGetWithResetRetry(ctx context.Context, rawURL string) (*http.Response, error) {
	// Pin the initial indexer host classification once before the first request so a
	// DNS-rebinding redirect hop cannot reclassify a public indexer as private.
	reqCtx := ctx
	if parsed, perr := url.Parse(rawURL); perr == nil && parsed.Hostname() != "" {
		origCls := classifyIndexerHost(ctx, parsed.Hostname())
		reqCtx = context.WithValue(ctx, indexerOriginClassKey{}, origCls)
		if origCls.resolved && !origCls.anyPrivate && !origCls.anyLoopback {
			reqCtx = context.WithValue(reqCtx, indexerDialScopeKey{}, indexerDialScope{
				blockPrivate:  true,
				blockLoopback: true,
			})
		}
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", indexerUserAgent)
		req.Header.Set("Accept", indexerAcceptHeader)
		if attempt > 0 {
			// Force a fresh connection on retry so a broken pooled keep-alive/HTTP2 stream is bypassed.
			req.Close = true
		}
		resp, err := s.client.Do(req)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if attempt == 0 && ctx.Err() == nil && isTransientConnReset(err) {
			continue
		}
		return nil, err
	}
	return nil, lastErr
}

func (s *Service) queryOne(ctx context.Context, id int64, name, proto, baseURL, apiKey string, params map[string]string, cats []int) ([]SearchResult, time.Duration, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, 0, err
	}
	if !strings.HasSuffix(u.Path, "/api") {
		u.Path = strings.TrimRight(u.Path, "/") + "/api"
	}
	q := u.Query()
	for k, v := range params {
		q.Set(k, v)
	}
	q.Set("limit", "100")
	if len(cats) > 0 {
		parts := make([]string, len(cats))
		for i, c := range cats {
			parts[i] = strconv.Itoa(c)
		}
		q.Set("cat", strings.Join(parts, ","))
	}
	if apiKey != "" {
		q.Set("apikey", apiKey)
	}
	u.RawQuery = q.Encode()

	if u.Host != "" && s.ledger != nil {
		_ = s.ledger.RecordOutboundHost(ctx, u.Host, "Indexer search ("+name+")")
	}

	if err := s.waitIndexerPace(ctx, id); err != nil {
		return nil, 0, err
	}

	resp, err := s.doGetWithResetRetry(ctx, u.String())
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		errSnippet, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		msg := "rate limited (HTTP 429)"
		wait, desc := rateLimitWait(resp.Header.Get("Retry-After"), errSnippet)
		if desc != "" {
			msg = "rate limited (HTTP 429: " + desc + ")"
		}
		return nil, wait, errors.New(msg)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		errSnippet, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		if resp.StatusCode == http.StatusForbidden && isCloudflareChallenge(resp, errSnippet) {
			return nil, 10 * time.Minute, errors.New("Cloudflare / anti-bot challenge blocked this indexer (HTTP 403) — configure FlareSolverr in Prowlarr or use an API-key feed")
		}
		switch code, desc, ok := parseFeedError(errSnippet); {
		case ok && (code == "100" || code == "101" || code == "102" || code == "910" || code == "500" || code == "501"):
			return feedErrorOutcome(code, desc, params, resp.Header.Get("Retry-After"))
		}
		return nil, 15 * time.Minute, fmt.Errorf("HTTP %d — invalid API key or access denied (check Index Master settings)", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		errSnippet, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		if isCloudflareChallenge(resp, errSnippet) {
			return nil, 10 * time.Minute, errors.New("Cloudflare / anti-bot challenge blocked this indexer (HTTP 503) — configure FlareSolverr in Prowlarr or use an API-key feed")
		}
		if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
			return nil, parseRetryAfter(ra), fmt.Errorf("indexer temporarily unavailable (HTTP 503, Retry-After: %s)", ra)
		}
		return nil, 0, fmt.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Some indexers send their API error with a matching HTTP status instead of 200.
		errSnippet, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		if code, desc, ok := parseFeedError(errSnippet); ok {
			return feedErrorOutcome(code, desc, params, resp.Header.Get("Retry-After"))
		}
		return nil, 0, fmt.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("read feed: %w", err)
	}
	tooLarge := len(raw) > maxFeedBytes
	if tooLarge {
		raw = raw[:maxFeedBytes]
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, 0, errors.New("indexer returned an empty response body")
	}
	// Newznab/Torznab returns HTTP 200 with <error code="100" description="..."/> on bad keys or quota limits.
	if code, desc, ok := parseFeedError(raw); ok {
		return feedErrorOutcome(code, desc, params, resp.Header.Get("Retry-After"))
	}

	var feed rssFeed
	if err := unmarshalFeedXML(raw, &feed); err != nil {
		if looksLikeHTML(resp.Header.Get("Content-Type"), raw) {
			return nil, 0, errors.New(htmlInsteadOfFeedHint)
		}
		// A bare "&" in one title or an answer cut off part-way: keep the releases that can be read.
		feed = rssFeed{}
		_ = unmarshalSloppyFeedXML(raw, &feed)
		if !strings.EqualFold(feed.XMLName.Local, "rss") || len(feed.Channel.Items) == 0 {
			if tooLarge {
				return nil, 0, errFeedTooLarge
			}
			return nil, 0, fmt.Errorf("xml decode: %w", err)
		}
	}
	// A well-formed (X)HTML page decodes "successfully" into an empty feed; never count it as a
	// healthy 0-result search, which would also reset the circuit breaker.
	if strings.EqualFold(feed.XMLName.Local, "html") {
		return nil, 0, errors.New(htmlInsteadOfFeedHint)
	}

	out := make([]SearchResult, 0, len(feed.Channel.Items))
	for _, it := range feed.Channel.Items {
		var sizeBytes int64
		var attrMagnet string
		var attrInfoHash string
		var seeders int
		seedersKnown := false
		passwordProtected := false
		for _, a := range it.Attrs {
			switch strings.ToLower(strings.TrimSpace(a.Name)) {
			case "size":
				// The size attribute is the release size; enclosure length is sometimes the NZB file's own size.
				if sizeBytes <= 0 {
					sizeBytes = parseFeedSize(a.Value)
				}
			case "magneturl":
				if strings.HasPrefix(strings.ToLower(strings.TrimSpace(a.Value)), "magnet:") {
					attrMagnet = strings.TrimSpace(a.Value)
				}
			case "infohash":
				h := strings.TrimSpace(a.Value)
				if (len(h) == 40 || len(h) == 64) && isHexASCII(h) {
					attrInfoHash = strings.ToLower(h)
				}
			case "seeders":
				if n, err := strconv.Atoi(strings.TrimSpace(a.Value)); err == nil && n >= 0 {
					seeders = n
					seedersKnown = true
				}
			case "password":
				pv := strings.ToLower(strings.TrimSpace(a.Value))
				if pv == "1" || pv == "2" || pv == "yes" || pv == "true" {
					passwordProtected = true
				}
			}
		}
		if passwordProtected {
			continue
		}
		if sizeBytes <= 0 {
			sizeBytes = parseFeedSize(it.Enclosure.Length)
		}
		if sizeBytes <= 0 {
			sizeBytes = parseFeedSize(it.Size)
		}
		title := strings.TrimSpace(it.Title)
		link := resolveFeedLink(u, it.Link)
		encURL := resolveFeedLink(u, it.Enclosure.URL)
		encType := strings.ToLower(strings.TrimSpace(it.Enclosure.Type))
		// In Newznab/Torznab RSS feeds, <enclosure url> is the canonical download link (often even
		// with type="application/octet-stream" or blank), whereas <link> is frequently the HTML details page.
		// When <enclosure> is missing or text/html on Torznab feeds, prefer <torznab:attr name="magneturl">
		// over an HTML details <link> so download clients receive the actual magnet URI.
		hasDirectEnclosure := encURL != "" && !strings.Contains(encType, "text/html")
		if hasDirectEnclosure {
			link = encURL
		} else if attrMagnet != "" {
			lowLink := strings.ToLower(link)
			if link == "" || (!strings.HasPrefix(lowLink, "magnet:") && !strings.HasSuffix(lowLink, ".torrent") && !strings.HasSuffix(lowLink, ".nzb")) {
				link = attrMagnet
			}
		}
		if (link == "" || strings.Contains(encType, "text/html")) && attrInfoHash != "" {
			if len(attrInfoHash) == 64 {
				link = "magnet:?xt=urn:btmh:1220" + attrInfoHash
			} else {
				link = "magnet:?xt=urn:btih:" + attrInfoHash
			}
			if title != "" {
				link += "&dn=" + url.QueryEscape(title)
			}
		}
		out = append(out, SearchResult{
			IndexerID:    id,
			IndexerName:  name,
			Protocol:     proto,
			Title:        title,
			Link:         link,
			SizeGB:       float64(sizeBytes) / (1024 * 1024 * 1024),
			Seeders:      seeders,
			SeedersKnown: seedersKnown,
			PublishDate:  strings.TrimSpace(it.PubDate),
		})
	}
	if tooLarge {
		return out, 0, errFeedPartlyRead
	}
	return out, 0, nil
}

// parseFeedError reads a Newznab/Torznab <error code="..." description="..."/> answer.
func parseFeedError(raw []byte) (code, desc string, ok bool) {
	var errXML struct {
		XMLName     xml.Name `xml:"error"`
		Code        string   `xml:"code,attr"`
		Description string   `xml:"description,attr"`
	}
	if unmarshalFeedXML(raw, &errXML) != nil || errXML.XMLName.Local != "error" {
		return "", "", false
	}
	code = strings.TrimSpace(errXML.Code)
	desc = strings.TrimSpace(errXML.Description)
	if desc == "" {
		desc = "API error " + code
	}
	return code, desc, true
}

// feedErrorOutcome turns an indexer's API error into a search outcome: no results for an ID search
// the indexer does not support, otherwise an error with the back-off that fits it.
func feedErrorOutcome(code, desc string, params map[string]string, retryAfter string) ([]SearchResult, time.Duration, error) {
	switch code {
	case "429":
		// Prowlarr/Jackett report rate-limited or disabled upstream indexers via HTTP 200 <error code="429"/>.
		wait := 10 * time.Minute
		if ra := strings.TrimSpace(retryAfter); ra != "" {
			wait = parseRetryAfter(ra)
		}
		return nil, wait, fmt.Errorf("indexer rate limited (429: %s)", desc)
	case "500", "501":
		// Daily API or download quota exhausted — cool down for 1 hour instead of retrying every 2 minutes.
		return nil, time.Hour, fmt.Errorf("indexer quota limit (%s: %s)", code, desc)
	case "100", "101", "102", "910":
		// Auth/account error — cool down for 15 minutes with clear credential guidance.
		return nil, 15 * time.Minute, fmt.Errorf("indexer auth error (%s: %s) — check API key or account status", code, desc)
	case "200":
		// Some older Newznab/Torznab trackers return 200 "Missing parameter" when tmdbid is unsupported.
		if fn := strings.ToLower(strings.TrimSpace(params["t"])); (fn == "movie" || fn == "tvsearch") && strings.TrimSpace(params["tmdbid"]) != "" {
			return []SearchResult{}, 0, nil
		}
		return nil, 0, fmt.Errorf("indexer error %s: %s", code, desc)
	case "201", "202", "203", "300":
		// Optional structured ID queries (t=movie / t=tvsearch with tmdbid) aren't supported by every
		// Newznab/Torznab tracker. Treat unsupported-function/no-such-item as 0 results so the indexer
		// stays healthy and immediately answers the automatic text-query fallback.
		if fn := strings.ToLower(strings.TrimSpace(params["t"])); fn == "movie" || fn == "tvsearch" {
			return []SearchResult{}, 0, nil
		}
		return nil, 0, fmt.Errorf("indexer error %s: %s", code, desc)
	default:
		return nil, 0, fmt.Errorf("indexer error %s: %s", code, desc)
	}
}

func (s *Service) getWithKey(ctx context.Context, id int64) (Indexer, string, error) {
	var ix Indexer
	var apiKey string
	var enabled, autoHunt int
	var cd sql.NullString
	err := s.db.Main.QueryRowContext(
		ctx,
		"SELECT id, name, protocol, base_url, api_key, enabled, auto_hunt, health_status, consecutive_failures, cooldown_until, last_error, last_checked_at "+
			"FROM indexers WHERE id = ?",
		id,
	).Scan(&ix.ID, &ix.Name, &ix.Protocol, &ix.BaseURL, &apiKey, &enabled, &autoHunt, &ix.HealthStatus, &ix.ConsecutiveFailures, &cd, &ix.LastError, &ix.LastCheckedAt)
	if err != nil {
		return Indexer{}, "", err
	}
	apiKey = s.db.MustDecryptSecret("indexers.api_key", apiKey)
	ix.HasAPIKey = apiKey != ""
	ix.Enabled = enabled != 0
	ix.AutoHunt = autoHunt != 0
	if cd.Valid {
		ix.CooldownUntil = &cd.String
	}
	return ix, apiKey, nil
}

func (s *Service) recordSuccess(ctx context.Context, id int64) (Indexer, error) {
	now := time.Now().UTC().Format(indexerTimeFormat)
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			ctx,
			"UPDATE indexers SET health_status = 'healthy', consecutive_failures = 0, cooldown_until = NULL, last_error = '', last_checked_at = ?, updated_at = ? WHERE id = ?",
			now, now, id,
		)
		return err
	})
	ix, _, err := s.getWithKey(ctx, id)
	return ix, err
}

// recordSearchSuccess marks an indexer healthy after a search completes, without wiping an active
// future cooldown (such as an HTTP 429 Retry-After pause) recorded by a concurrent in-flight search.
func (s *Service) recordSearchSuccess(ctx context.Context, id int64) (Indexer, error) {
	now := time.Now().UTC().Format(indexerTimeFormat)
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var existingCD string
		_ = tx.QueryRowContext(ctx, "SELECT COALESCE(cooldown_until, '') FROM indexers WHERE id = ?", id).Scan(&existingCD)
		if existingCD != "" && existingCD > now {
			_, err := tx.ExecContext(
				ctx,
				"UPDATE indexers SET last_checked_at = ?, updated_at = ? WHERE id = ?",
				now, now, id,
			)
			return err
		}
		_, err := tx.ExecContext(
			ctx,
			"UPDATE indexers SET health_status = 'healthy', consecutive_failures = 0, cooldown_until = NULL, last_error = '', last_checked_at = ?, updated_at = ? WHERE id = ?",
			now, now, id,
		)
		return err
	})
	ix, _, err := s.getWithKey(ctx, id)
	return ix, err
}

func truncateIndexerErr(msg string, maxRunes int) string {
	r := []rune(msg)
	if len(r) <= maxRunes {
		return msg
	}
	if maxRunes <= 3 {
		return string(r[:maxRunes])
	}
	return string(r[:maxRunes-3]) + "..."
}

// recordRateLimit puts an indexer into immediate bounded cooldown honoring HTTP 429 Retry-After.
func (s *Service) recordRateLimit(ctx context.Context, id int64, msg, secret string, wait time.Duration) (Indexer, error) {
	msg = truncateIndexerErr(redactSecret(strings.TrimSpace(msg), secret), 240)
	nowDT := time.Now().UTC()
	now := nowDT.Format(indexerTimeFormat)
	cd := nowDT.Add(wait).Format(indexerTimeFormat)
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		// A longer back-off that is already running is kept.
		var existingCD string
		_ = tx.QueryRowContext(ctx, "SELECT COALESCE(cooldown_until, '') FROM indexers WHERE id = ?", id).Scan(&existingCD)
		if len(existingCD) == len(cd) && existingCD > cd {
			cd = existingCD
		}
		_, err := tx.ExecContext(
			ctx,
			"UPDATE indexers SET health_status = 'cooldown', consecutive_failures = consecutive_failures + 1, cooldown_until = ?, last_error = ?, last_checked_at = ?, updated_at = ? WHERE id = ?",
			cd, msg, now, now, id,
		)
		return err
	})
	ix, _, err := s.getWithKey(ctx, id)
	return ix, err
}

// recordLastError shows a problem on the indexer without touching its health or cooldown.
func (s *Service) recordLastError(ctx context.Context, id int64, msg string) {
	msg = truncateIndexerErr(strings.TrimSpace(msg), 240)
	now := time.Now().UTC().Format(indexerTimeFormat)
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE indexers SET last_error = ?, last_checked_at = ?, updated_at = ? WHERE id = ?", msg, now, now, id)
		return err
	})
}

// Smart circuit-breaker: short 2-minute cooldown after 3 failures instead of multi-hour bans.
func (s *Service) recordFailure(ctx context.Context, id int64, msg string, secret string) (Indexer, error) {
	msg = truncateIndexerErr(redactSecret(strings.TrimSpace(msg), secret), 240)
	nowDT := time.Now().UTC()
	now := nowDT.Format(indexerTimeFormat)
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var fails int
		var existingCD string
		_ = tx.QueryRowContext(ctx, "SELECT consecutive_failures, COALESCE(cooldown_until, '') FROM indexers WHERE id = ?", id).Scan(&fails, &existingCD)
		fails++
		status := "degraded"
		newCD := ""
		if fails >= 3 {
			status = "cooldown"
			newCD = nowDT.Add(2 * time.Minute).Format(indexerTimeFormat)
		}
		// Never wipe or shorten an existing active cooldown (e.g. a 1-hour HTTP 429 Retry-After).
		if existingCD != "" && existingCD > now {
			if newCD == "" || existingCD > newCD {
				newCD = existingCD
				status = "cooldown"
			}
		}
		var cd any = nil
		if newCD != "" {
			cd = newCD
		}
		_, err := tx.ExecContext(
			ctx,
			"UPDATE indexers SET health_status = ?, consecutive_failures = ?, cooldown_until = ?, last_error = ?, last_checked_at = ?, updated_at = ? WHERE id = ?",
			status, fails, cd, msg, now, now, id,
		)
		return err
	})
	ix, _, err := s.getWithKey(ctx, id)
	return ix, err
}

var feedSizeUnits = map[string]float64{
	"": 1, "b": 1, "byte": 1, "bytes": 1,
	"k": 1 << 10, "kb": 1 << 10, "kib": 1 << 10,
	"m": 1 << 20, "mb": 1 << 20, "mib": 1 << 20,
	"g": 1 << 30, "gb": 1 << 30, "gib": 1 << 30,
	"t": 1 << 40, "tb": 1 << 40, "tib": 1 << 40,
}

// parseFeedSize reads a release size in bytes. Some indexers write it as a decimal ("4294967296.0"),
// with thousands separators or with a unit ("45.5 GB"); 0 means unknown.
func parseFeedSize(raw string) int64 {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return max(n, 0)
	}
	cut := len(s)
	for cut > 0 && s[cut-1] >= 'a' && s[cut-1] <= 'z' {
		cut--
	}
	num, unit := strings.TrimSpace(s[:cut]), s[cut:]
	mult, ok := feedSizeUnits[unit]
	if !ok || num == "" {
		return 0
	}
	if unit != "" && strings.Count(num, ",") == 1 && !strings.Contains(num, ".") {
		before, after, _ := strings.Cut(num, ",")
		// Treat a single comma as a decimal separator (e.g. "1,5 GB", "0,500 GB") unless it looks
		// like an English thousands separator (e.g. "1,234 MB" with a non-zero prefix and 3 digits).
		if len(after) != 3 || before == "0" {
			num = before + "." + after
		}
	}
	num = strings.ReplaceAll(num, ",", "")
	if strings.ContainsAny(num, "xnip_") {
		return 0
	}
	f, err := strconv.ParseFloat(num, 64)
	if err != nil || math.IsNaN(f) || f <= 0 {
		return 0
	}
	f *= mult
	if f >= 1<<60 {
		return 0
	}
	return int64(f)
}

func isHexASCII(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func buildCapsURL(baseURL, apiKey string) string {
	u, err := url.Parse(baseURL)
	if err != nil {
		return baseURL
	}
	if !strings.HasSuffix(u.Path, "/api") {
		u.Path = strings.TrimRight(u.Path, "/") + "/api"
	}
	q := u.Query()
	q.Set("t", "caps")
	if apiKey != "" {
		q.Set("apikey", apiKey)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

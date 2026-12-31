package apps

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

type AppInstance struct {
	ID              int64  `json:"id"`
	AppType         string `json:"app_type"` // radarr | sonarr | prowlarr | lidarr | readarr | swaparr
	Name            string `json:"name"`
	BaseURL         string `json:"base_url"`
	HasAPIKey       bool   `json:"has_api_key"`
	Enabled         bool   `json:"enabled"`
	Status          string `json:"status"`
	VersionDetected string `json:"version_detected"`
	LastError       string `json:"last_error"`
	LastCheckedAt   string `json:"last_checked_at"`
	CreatedAt       string `json:"created_at"`
}

// ErrNotFound is returned when an app instance id does not exist (instead of the opaque "sql: no rows" error).
var ErrNotFound = errors.New("app instance not found")

type CreateInput struct {
	AppType string `json:"app_type"`
	Name    string `json:"name"`
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key"`
}

type Service struct {
	db      *db.Manager
	http    *http.Client
	arrHTTP *http.Client

	pollMu     sync.Mutex
	appBackoff map[int64]*appPollBackoff
	nowFunc    func() time.Time
}

type appPollBackoff struct {
	consecutiveFails int
	backoffUntil     time.Time
	lastErr          string
}

var (
	appNAT64Prefix      = netip.MustParsePrefix("64:ff9b::/96")
	appNAT64LocalPrefix = netip.MustParsePrefix("64:ff9b:1::/48")
	app6to4Prefix       = netip.MustParsePrefix("2002::/16")
	appAWSIMDS6         = netip.MustParseAddr("fd00:ec2::254")
	appAzureWireServer  = netip.MustParseAddr("168.63.129.16")
	appAlibabaIMDS      = netip.MustParseAddr("100.100.100.200")
)

func isForbiddenAppEmbeddedV4(v4 netip.Addr) bool {
	return v4.IsLinkLocalUnicast() || v4.IsLinkLocalMulticast() || v4.IsMulticast() || v4.IsUnspecified() || v4 == appAzureWireServer || v4 == appAlibabaIMDS
}

// checkAppDialAddress enforces dial-time SSRF protection for connected *arr app clients:
// allows loopback and LAN/Docker addresses, blocks cloud metadata (169.254.0.0/16, 168.63.129.16,
// 100.100.100.200, fd00:ec2::254, NAT64 64:ff9b::/96 & 64:ff9b:1::/48, 6to4 2002::/16), scoped
// IPv6, link-local (fe80::/10), multicast, and unspecified addresses.
func checkAppDialAddress(address string) error {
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
		return fmt.Errorf("%w: scoped IPv6 address %s", errAppDialBlocked, addr.String())
	}
	if appNAT64LocalPrefix.Contains(addr) {
		return fmt.Errorf("app dial blocked for local-use NAT64 address %s", addr.String())
	}
	if appNAT64Prefix.Contains(addr) {
		b := addr.As16()
		embedded := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		if isForbiddenAppEmbeddedV4(embedded) {
			return fmt.Errorf("app dial blocked for NAT64 forbidden address %s (%s)", addr.String(), embedded.String())
		}
	}
	if app6to4Prefix.Contains(addr) {
		b := addr.As16()
		embedded := netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})
		if isForbiddenAppEmbeddedV4(embedded) {
			return fmt.Errorf("app dial blocked for 6to4 forbidden address %s (%s)", addr.String(), embedded.String())
		}
	}
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return fmt.Errorf("%w: forbidden address %s", errAppDialBlocked, addr.String())
	}
	if addr == appAWSIMDS6 || addr == appAzureWireServer || addr == appAlibabaIMDS {
		return fmt.Errorf("%w: metadata address %s", errAppDialBlocked, addr.String())
	}
	return nil
}

// errAppDialBlocked is reported when an app points at a link-local or cloud metadata address.
var errAppDialBlocked = errors.New("app dial blocked")

func NewService(dbm *db.Manager) *Service {
	noRedirect := func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	dialer := &net.Dialer{
		Timeout:   8 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, c syscall.RawConn) error {
			return checkAppDialAddress(address)
		},
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialContext = dialer.DialContext
	return &Service{
		db: dbm,
		http: &http.Client{
			Timeout:       8 * time.Second,
			Transport:     tr,
			CheckRedirect: noRedirect,
		},
		arrHTTP: &http.Client{
			Timeout:       15 * time.Second,
			Transport:     tr,
			CheckRedirect: noRedirect,
		},
		appBackoff: map[int64]*appPollBackoff{},
		nowFunc:    time.Now,
	}
}

func (s *Service) List(ctx context.Context, appType string) ([]AppInstance, error) {
	appType = strings.ToLower(strings.TrimSpace(appType))
	var rows *sql.Rows
	var err error
	if appType != "" {
		rows, err = s.db.Main.QueryContext(ctx,
			"SELECT id, app_type, name, base_url, api_key, enabled, status, version_detected, last_error, COALESCE(last_checked_at, ''), created_at "+
				"FROM external_apps WHERE app_type = ? ORDER BY id DESC", appType)
	} else {
		rows, err = s.db.Main.QueryContext(ctx,
			"SELECT id, app_type, name, base_url, api_key, enabled, status, version_detected, last_error, COALESCE(last_checked_at, ''), created_at "+
				"FROM external_apps ORDER BY app_type ASC, id DESC")
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AppInstance{}
	for rows.Next() {
		var a AppInstance
		var key string
		var en int
		if err := rows.Scan(&a.ID, &a.AppType, &a.Name, &a.BaseURL, &key, &en, &a.Status, &a.VersionDetected, &a.LastError, &a.LastCheckedAt, &a.CreatedAt); err != nil {
			return nil, err
		}
		a.HasAPIKey = key != ""
		a.Enabled = en != 0
		out = append(out, a)
	}
	return out, rows.Err()
}

func normalizeAppBaseURL(raw string) string {
	b := strings.TrimSpace(raw)
	if b != "" && !strings.Contains(b, "://") {
		looksLikeScheme := false
		if colon := strings.IndexByte(b, ':'); colon > 0 {
			rest := b[colon+1:]
			if slash := strings.IndexByte(rest, '/'); slash >= 0 {
				rest = rest[:slash]
			}
			allDigits := len(rest) > 0
			for i := 0; i < len(rest); i++ {
				if rest[i] < '0' || rest[i] > '9' {
					allDigits = false
					break
				}
			}
			if !allDigits && !strings.HasPrefix(b, "[") {
				looksLikeScheme = true
			}
		}
		if !looksLikeScheme {
			b = "http://" + b
		}
	}
	b = strings.TrimRight(b, "/")
	low := strings.ToLower(b)
	for _, suf := range []string{"/api/v3/system/status", "/api/v1/system/status", "/api/v3", "/api/v1", "/api"} {
		if strings.HasSuffix(low, suf) {
			b = strings.TrimRight(b[:len(b)-len(suf)], "/")
			low = strings.ToLower(b)
		}
	}
	return b
}

func (s *Service) Create(ctx context.Context, in CreateInput) (AppInstance, error) {
	at := strings.ToLower(strings.TrimSpace(in.AppType))
	switch at {
	case "radarr", "sonarr", "prowlarr", "lidarr", "readarr", "swaparr":
	default:
		return AppInstance{}, errors.New("unsupported app_type")
	}
	name := strings.TrimSpace(in.Name)
	base := normalizeAppBaseURL(in.BaseURL)
	if name == "" || base == "" {
		return AppInstance{}, errors.New("name and base_url are required")
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return AppInstance{}, errors.New("base_url must be a valid http:// or https:// URL")
	}
	if u.User != nil {
		return AppInstance{}, errors.New("base_url must not contain credentials; use the API key field instead")
	}
	if u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(base, "?#") {
		return AppInstance{}, errors.New("base_url must not contain a query string or fragment")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var id int64
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			"INSERT INTO external_apps (app_type, name, base_url, api_key, enabled, status, created_at, updated_at) VALUES (?, ?, ?, ?, 1, 'untested', ?, ?)",
			at, name, base, s.db.EncryptSecret("external_apps.api_key", strings.TrimSpace(in.APIKey)), now, now,
		)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return nil
	})
	if err != nil {
		return AppInstance{}, err
	}
	return AppInstance{
		ID: id, AppType: at, Name: name, BaseURL: base, HasAPIKey: strings.TrimSpace(in.APIKey) != "",
		Enabled: true, Status: "untested", CreatedAt: now,
	}, nil
}

func (s *Service) GetWithKey(ctx context.Context, id int64) (appType, baseURL, apiKey string, err error) {
	err = s.db.Main.QueryRowContext(ctx, "SELECT app_type, base_url, api_key FROM external_apps WHERE id = ?", id).Scan(&appType, &baseURL, &apiKey)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err == nil {
		apiKey = s.db.MustDecryptSecret("external_apps.api_key", apiKey)
	}
	return
}

func (s *Service) Delete(ctx context.Context, id int64) error {
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM external_apps WHERE id = ?", id)
		return err
	}); err != nil {
		return err
	}
	s.ResetPollBackoff(id)
	return nil
}

// TestConnection probes the live *arr system/status API and stores detected version & status.
func (s *Service) TestConnection(ctx context.Context, id int64) (AppInstance, error) {
	at, baseURL, apiKey, err := s.GetWithKey(ctx, id)
	if err != nil {
		return AppInstance{}, err
	}
	apiVer := "v3"
	if at == "prowlarr" || at == "lidarr" || at == "readarr" {
		apiVer = "v1"
	}
	endpoint := fmt.Sprintf("%s/api/%s/system/status", baseURL, apiVer)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return AppInstance{}, err
	}
	if apiKey != "" {
		req.Header.Set("X-Api-Key", apiKey)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	status := "connected"
	ver := ""
	lastErr := ""

	resp, err := s.http.Do(req)
	if err != nil {
		status = "error"
		lastErr = fmt.Sprintf("could not reach %s: %v", at, err)
	} else {
		defer resp.Body.Close()
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		switch {
		case resp.StatusCode >= 300 && resp.StatusCode < 400:
			status = "error"
			lastErr = fmt.Sprintf("HTTP %d redirect — if %s uses a URL Base, include it in Base URL (e.g. %s/%s)", resp.StatusCode, at, baseURL, at)
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			status = "error"
			lastErr = fmt.Sprintf("API key rejected (HTTP %d) — check Settings -> General -> API Key in %s", resp.StatusCode, at)
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			if strings.Contains(ct, "text/html") {
				status = "error"
				lastErr = fmt.Sprintf("Received HTML page instead of JSON API from %s (check Base URL & API key)", endpoint)
			} else {
				var payload struct {
					Version string `json:"version"`
					AppName string `json:"appName"`
				}
				if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&payload) != nil || strings.TrimSpace(payload.Version) == "" {
					status = "error"
					lastErr = "Invalid system/status response (missing version)"
				} else if payload.AppName != "" && !strings.EqualFold(strings.TrimSpace(payload.AppName), at) {
					status = "error"
					lastErr = fmt.Sprintf("App mismatch: this URL responded as %s, not %s", payload.AppName, at)
				} else {
					ver = payload.Version
				}
			}
		default:
			status = "error"
			lastErr = fmt.Sprintf("HTTP %d from %s", resp.StatusCode, endpoint)
		}
	}

	writeErr := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE external_apps SET status = ?, version_detected = ?, last_error = ?, last_checked_at = ?, updated_at = ? WHERE id = ?",
			status, ver, lastErr, now, now, id,
		)
		return err
	})
	if status == "connected" {
		s.ResetPollBackoff(id)
	}
	if writeErr != nil {
		return AppInstance{ID: id, AppType: at, BaseURL: baseURL, Status: status, VersionDetected: ver, LastError: lastErr}, writeErr
	}

	list, _ := s.List(ctx, "")
	for _, a := range list {
		if a.ID == id {
			return a, nil
		}
	}
	return AppInstance{ID: id, AppType: at, BaseURL: baseURL, Status: status, VersionDetected: ver, LastError: lastErr}, nil
}

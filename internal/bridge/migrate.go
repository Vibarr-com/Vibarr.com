package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

type MigrateInput struct {
	App     string `json:"app"` // radarr | sonarr | prowlarr
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key"`
	// DryRun reads the other app and reports what an import would do without changing anything.
	DryRun       bool          `json:"dry_run,omitempty"`
	PathMappings []PathMapping `json:"path_mappings,omitempty"`
	// MissingFiles decides what happens to titles whose file the other app has but Vibarr cannot see:
	// "keep" (default) adds them without searching for them again, "skip" leaves them out,
	// "download" lets Vibarr search for them like any missing title.
	MissingFiles string `json:"missing_files,omitempty"`
}

type MigrateReport struct {
	App         string   `json:"app"`
	DryRun      bool     `json:"dry_run,omitempty"`
	Found       int      `json:"found"`
	Imported    int      `json:"imported"`
	Skipped     int      `json:"skipped"`
	SkipReasons []string `json:"skip_reasons,omitempty"`
	// Existing counts titles (or indexers) Vibarr already has; a new import leaves them as they are.
	Existing int `json:"existing"`
	// NotMonitored counts titles the other app does not monitor; they come over not monitored.
	NotMonitored int `json:"not_monitored"`
	// WithFiles counts files the other app has; FilesFound of them are inside Vibarr's library
	// folders and are linked as they are, FilesMissing are not visible to Vibarr.
	WithFiles    int `json:"with_files"`
	FilesFound   int `json:"files_found"`
	FilesLinked  int `json:"files_linked"`
	FilesMissing int `json:"files_missing"`
	// Kept counts titles (movies) or episodes (series) held back from searching because their file is not visible.
	Kept int `json:"kept"`
	// EpisodesLeftOut counts episodes without a file that the other app does not monitor.
	EpisodesLeftOut int `json:"episodes_left_out"`
	Specials        int `json:"specials"`
	Anime           int `json:"anime"`
	Tagged          int `json:"tagged"`
	Disabled        int `json:"disabled"`

	Folders  []FolderReport  `json:"folders,omitempty"`
	Profiles []ProfileReport `json:"profiles,omitempty"`
	CanUndo  bool            `json:"can_undo,omitempty"`
}

type TestReport struct {
	App       string `json:"app"`
	AppName   string `json:"app_name"`
	Version   string `json:"version"`
	ItemCount int    `json:"item_count"`
	LatencyMS int64  `json:"latency_ms"`
	OK        bool   `json:"ok"`
	Detail    string `json:"detail"`
}

// Service implements one-click migration strictly against latest *arr APIs
// (Radarr v5+ /api/v3, Sonarr v4+ /api/v3, Prowlarr v1+ /api/v1).
type Service struct {
	movies   *movies.Service
	tv       *tv.Service
	indexers *indexers.Service
	client   *http.Client

	dbm      *db.Manager
	roots    func(context.Context) ([]LibraryRoot, error)
	profiles func(context.Context) ([]decision.IntentProfile, error)

	undoMu sync.Mutex
	undo   undoRecord
	// testTimeout bounds a single connection test (status + item count) so an unreachable
	// host or a stalled reverse proxy fails fast instead of waiting for the 60s migration timeout.
	testTimeout time.Duration
}

// errUnexpectedPayload marks a 2xx response whose body was not the JSON shape the *arr API returns.
var errUnexpectedPayload = errors.New("unexpected response format")

// NormalizeBridgeURL trims trailing slashes, auto-prefixes http:// when a bare host:port
// (like "127.0.0.1:7878" or "radarr:7878/api/v3") is pasted without a scheme, and strips
// accidental *arr API path suffixes while preserving reverse-proxy subpaths like /radarr.
func NormalizeBridgeURL(raw string) string {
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
	for _, suf := range []string{
		"/api/v3/system/status", "/api/v1/system/status",
		"/api/v3/movie", "/api/v3/series", "/api/v1/indexer",
		"/api/v3", "/api/v1", "/api",
	} {
		if strings.HasSuffix(low, suf) {
			b = strings.TrimRight(b[:len(b)-len(suf)], "/")
			low = strings.ToLower(b)
		}
	}
	return b
}

func NewService(movieSvc *movies.Service, tvSvc *tv.Service, indexerSvc *indexers.Service) *Service {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, c syscall.RawConn) error {
			return indexers.CheckDialAddress(address)
		},
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialContext = dialer.DialContext
	return &Service{
		movies:      movieSvc,
		tv:          tvSvc,
		indexers:    indexerSvc,
		testTimeout: 15 * time.Second,
		client: &http.Client{
			Timeout:   60 * time.Second,
			Transport: tr,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return errors.New("too many redirects — enter the direct URL")
				}
				scheme := strings.ToLower(req.URL.Scheme)
				if scheme != "http" && scheme != "https" {
					return fmt.Errorf("refused redirect to unsupported scheme %q", req.URL.Scheme)
				}
				if len(via) > 0 {
					prev := via[len(via)-1]
					if strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
						return errors.New("refused https-to-http redirect downgrade — enter the direct URL")
					}
					if !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
						return fmt.Errorf("refused cross-host redirect to %s (protects your API key) — enter the final URL directly", req.URL.Host)
					}
				}
				return nil
			},
		},
	}
}

func humanizeBridgeErr(app, baseURL string, err error) string {
	msg := err.Error()
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(low, "no such host"):
		return fmt.Sprintf("Cannot resolve host in %s — use the server's LAN IP or 127.0.0.1 if Vibarr is outside that Docker network", baseURL)
	case strings.Contains(low, "connection refused"):
		return fmt.Sprintf("Connection refused at %s — verify %s is running and the port matches", baseURL, app)
	case strings.Contains(low, "deadline exceeded") || strings.Contains(low, "i/o timeout") || strings.Contains(low, "timeout awaiting"):
		return fmt.Sprintf("Timed out connecting to %s — verify host IP, firewall, or reverse proxy", baseURL)
	case strings.Contains(low, "http response to https client"):
		return fmt.Sprintf("%s speaks plain HTTP — change https:// to http:// in the URL", baseURL)
	case strings.Contains(low, "x509:") || strings.Contains(low, "tls:") || strings.Contains(low, "certificate"):
		return fmt.Sprintf("TLS certificate error at %s — use the plain http:// LAN URL or install a trusted certificate", baseURL)
	case errors.Is(err, errUnexpectedPayload):
		return fmt.Sprintf("Unexpected response from %s — it did not return %s API data; verify the app type and URL Base subpath", baseURL, bridgeAppLabel(app))
	case strings.Contains(low, "connection reset") || strings.HasSuffix(low, ": eof") || strings.Contains(low, "unexpected eof"):
		return fmt.Sprintf("Connection to %s was closed unexpectedly — check the port and whether a proxy requires https://", baseURL)
	default:
		return msg
	}
}

func bridgeAppLabel(app string) string {
	switch app {
	case "radarr":
		return "Radarr"
	case "sonarr":
		return "Sonarr"
	case "prowlarr":
		return "Prowlarr"
	default:
		return app
	}
}

// TestConnection verifies an *arr URL & API key before migrating, checks app identity (e.g. Radarr vs Sonarr),
// and returns the upstream version and item count.
func (s *Service) TestConnection(ctx context.Context, in MigrateInput) (TestReport, error) {
	app := strings.ToLower(strings.TrimSpace(in.App))
	baseURL := NormalizeBridgeURL(in.BaseURL)
	apiKey := strings.TrimSpace(in.APIKey)
	if baseURL == "" || apiKey == "" {
		return TestReport{}, errors.New("base_url and api_key are required")
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return TestReport{}, errors.New("base_url must be a valid http/https URL")
	}
	var statusPath, countPath string
	switch app {
	case "radarr":
		statusPath, countPath = "/api/v3/system/status", "/api/v3/movie"
	case "sonarr":
		statusPath, countPath = "/api/v3/system/status", "/api/v3/series"
	case "prowlarr":
		statusPath, countPath = "/api/v1/system/status", "/api/v1/indexer"
	default:
		return TestReport{}, errors.New("app must be radarr, sonarr, or prowlarr")
	}
	if s.movies != nil {
		_ = s.movies.RecordOutboundHost(ctx, u.Host, "Bridge connection test ("+app+")")
	}

	if s.testTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.testTimeout)
		defer cancel()
	}

	start := time.Now()
	var st struct {
		AppName string `json:"appName"`
		Version string `json:"version"`
	}
	if err := s.fetchJSON(ctx, baseURL+statusPath, apiKey, &st); err != nil {
		return TestReport{App: app, OK: false, LatencyMS: time.Since(start).Milliseconds(), Detail: humanizeBridgeErr(bridgeAppLabel(app), baseURL, err)}, nil
	}
	latency := time.Since(start).Milliseconds()
	if st.AppName != "" && !strings.EqualFold(st.AppName, app) {
		return TestReport{
			App:       app,
			AppName:   st.AppName,
			Version:   st.Version,
			LatencyMS: latency,
			OK:        false,
			Detail:    fmt.Sprintf("This address answers as %s %s, not %s. Check the port, or pick %s above.", st.AppName, st.Version, bridgeAppLabel(app), st.AppName),
		}, nil
	}
	count, err := s.countJSONArray(ctx, baseURL+countPath, apiKey)
	if err != nil {
		return TestReport{
			App:       app,
			AppName:   st.AppName,
			Version:   st.Version,
			LatencyMS: latency,
			OK:        false,
			Detail:    fmt.Sprintf("Connected to %s %s, but listing items failed: %s", st.AppName, st.Version, humanizeBridgeErr(bridgeAppLabel(app), baseURL, err)),
		}, nil
	}
	return TestReport{
		App:       app,
		AppName:   st.AppName,
		Version:   st.Version,
		ItemCount: count,
		LatencyMS: latency,
		OK:        true,
		Detail:    fmt.Sprintf("Connected to %s %s (%d items ready · %d ms)", st.AppName, st.Version, count, latency),
	}, nil
}

func (s *Service) Migrate(ctx context.Context, in MigrateInput) (MigrateReport, error) {
	app := strings.ToLower(strings.TrimSpace(in.App))
	baseURL := NormalizeBridgeURL(in.BaseURL)
	apiKey := strings.TrimSpace(in.APIKey)
	if baseURL == "" || apiKey == "" {
		return MigrateReport{}, errors.New("base_url and api_key are required")
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return MigrateReport{}, errors.New("base_url must be a valid http/https URL")
	}
	if app != "radarr" && app != "sonarr" && app != "prowlarr" {
		return MigrateReport{}, errors.New("app must be radarr, sonarr, or prowlarr")
	}

	if s.movies != nil {
		_ = s.movies.RecordOutboundHost(ctx, u.Host, "One-click migration ("+app+")")
	}

	// Verify app identity before migrating so a Radarr import never runs against a Sonarr URL.
	statusPath := "/api/v3/system/status"
	if app == "prowlarr" {
		statusPath = "/api/v1/system/status"
	}
	var st struct {
		AppName string `json:"appName"`
		Version string `json:"version"`
	}
	if err := s.fetchJSON(ctx, baseURL+statusPath, apiKey, &st); err == nil {
		if st.AppName != "" && !strings.EqualFold(st.AppName, app) {
			return MigrateReport{}, fmt.Errorf("this address answers as %s %s, not %s. Check the port, or pick %s above", st.AppName, st.Version, bridgeAppLabel(app), st.AppName)
		}
	}

	var rep MigrateReport
	switch app {
	case "radarr":
		rep, err = s.migrateRadarr(ctx, baseURL, apiKey, in)
	case "sonarr":
		rep, err = s.migrateSonarr(ctx, baseURL, apiKey, in)
	default:
		rep, err = s.migrateProwlarr(ctx, baseURL, apiKey, in.DryRun)
	}
	if err != nil {
		// Same plain-English hints as the connection test instead of raw Go dial/JSON errors.
		return rep, errors.New(humanizeBridgeErr(bridgeAppLabel(app), baseURL, err))
	}
	return rep, nil
}

const (
	maxBridgeStreamBytes    = 256 << 20 // 256 MiB streaming cap (handles 50,000+ movie Radarr/Sonarr libraries cleanly)
	maxBridgeMigrationItems = 50000     // hard element cap on Radarr/Sonarr library arrays
	maxBridgeProwlarrItems  = 2000      // hard element cap on Prowlarr indexer arrays
	maxBridgeSeasonsPerShow = 200       // hard cap on seasons decoded per Sonarr series
)

func (s *Service) openJSONResponse(ctx context.Context, endpoint, apiKey string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Api-Key", apiKey)
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("API key rejected (HTTP %d) — copy your API Key from Settings → General → Security", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, errors.New("API endpoint not found (HTTP 404) — verify the app type and URL Base subpath (e.g. /radarr)")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("upstream returned HTTP %d", resp.StatusCode)
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/html") {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, errors.New("received an HTML login page instead of JSON — bypass reverse-proxy auth for /api or use the local LAN/Docker URL")
	}
	return resp, nil
}

func peekJSONReader(body io.Reader) (io.Reader, error) {
	// Peek the first non-whitespace byte so HTML error/login pages with wrong Content-Type
	// still produce an actionable hint instead of a raw JSON syntax error.
	var first [1]byte
	var prefix []byte
	for len(prefix) < 256 {
		n, err := body.Read(first[:])
		if n > 0 {
			b := first[0]
			prefix = append(prefix, b)
			if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
				if b == '<' {
					return nil, errors.New("received an HTML login page instead of JSON — bypass reverse-proxy auth for /api or use the local LAN/Docker URL")
				}
				break
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
	}
	return io.MultiReader(strings.NewReader(string(prefix)), body), nil
}

func decodeJSONStream(body io.Reader, dest any) error {
	combined, err := peekJSONReader(body)
	if err != nil {
		return err
	}
	if err := json.NewDecoder(combined).Decode(dest); err != nil {
		return fmt.Errorf("%w: %v", errUnexpectedPayload, err)
	}
	return nil
}

// streamJSONArray decodes a top-level JSON array one item at a time with a strict element cap
// so a huge or adversarial *arr payload cannot exhaust RAM before validation.
func streamJSONArray[T any](ctx context.Context, body io.Reader, maxItems int, onItem func(T) error) (int, error) {
	combined, err := peekJSONReader(body)
	if err != nil {
		return 0, err
	}
	dec := json.NewDecoder(combined)
	tok, err := dec.Token()
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errUnexpectedPayload, err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return 0, fmt.Errorf("%w: expected JSON array", errUnexpectedPayload)
	}
	count := 0
	for dec.More() {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		if count >= maxItems {
			return count, fmt.Errorf("upstream list exceeds maximum supported size (%d items)", maxItems)
		}
		var item T
		if err := dec.Decode(&item); err != nil {
			return count, fmt.Errorf("%w: %v", errUnexpectedPayload, err)
		}
		count++
		if err := onItem(item); err != nil {
			return count, err
		}
	}
	if _, err := dec.Token(); err != nil {
		return count, fmt.Errorf("%w: %v", errUnexpectedPayload, err)
	}
	return count, nil
}

func (s *Service) fetchJSON(ctx context.Context, endpoint, apiKey string, dest any) error {
	resp, err := s.openJSONResponse(ctx, endpoint, apiKey)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return decodeJSONStream(io.LimitReader(resp.Body, maxBridgeStreamBytes), dest)
}

// countJSONArray streams a top-level JSON array and counts its elements in O(1) memory,
// so testing a 10,000+ movie Radarr library (50+ MiB JSON) never spikes RAM or hits a small buffer cap.
func (s *Service) countJSONArray(ctx context.Context, endpoint, apiKey string) (int, error) {
	resp, err := s.openJSONResponse(ctx, endpoint, apiKey)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	limited := io.LimitReader(resp.Body, maxBridgeStreamBytes)
	var first [1]byte
	var prefix []byte
	for len(prefix) < 256 {
		n, rerr := limited.Read(first[:])
		if n > 0 {
			b := first[0]
			prefix = append(prefix, b)
			if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
				if b == '<' {
					return 0, errors.New("received an HTML login page instead of JSON — bypass reverse-proxy auth for /api or use the local LAN/Docker URL")
				}
				break
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return 0, rerr
		}
	}
	dec := json.NewDecoder(io.MultiReader(strings.NewReader(string(prefix)), limited))
	tok, err := dec.Token()
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errUnexpectedPayload, err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return 0, fmt.Errorf("%w: expected JSON array", errUnexpectedPayload)
	}
	count := 0
	var discard struct{}
	for dec.More() {
		if err := dec.Decode(&discard); err != nil {
			return 0, fmt.Errorf("%w: %v", errUnexpectedPayload, err)
		}
		count++
	}
	if _, err := dec.Token(); err != nil {
		return 0, fmt.Errorf("%w: %v", errUnexpectedPayload, err)
	}
	return count, nil
}

type arrImage struct {
	CoverType string `json:"coverType"`
	RemoteURL string `json:"remoteUrl"`
	URL       string `json:"url"`
}

func isSafePosterURL(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n\"'<>\\") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return false
		}
	}
	for k := range u.Query() {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "apikey", "api_key", "token", "pass", "password", "key", "secret":
			return false
		}
	}
	return true
}

func extractArrPoster(images []arrImage) string {
	for _, img := range images {
		if !strings.EqualFold(strings.TrimSpace(img.CoverType), "poster") {
			continue
		}
		for _, cand := range []string{img.RemoteURL, img.URL} {
			cand = strings.TrimSpace(cand)
			if isSafePosterURL(cand) {
				return cand
			}
		}
	}
	return ""
}

func (s *Service) migrateProwlarr(ctx context.Context, baseURL, apiKey string, dryRun bool) (MigrateReport, error) {
	type prowlarrItem struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		Protocol string `json:"protocol"`
		Enable   bool   `json:"enable"`
	}
	resp, err := s.openJSONResponse(ctx, baseURL+"/api/v1/indexer", apiKey)
	if err != nil {
		return MigrateReport{}, err
	}
	defer resp.Body.Close()

	existing := map[string]bool{}
	if list, lerr := s.indexers.List(ctx); lerr == nil {
		for _, ix := range list {
			existing[strings.ToLower(strings.TrimRight(ix.BaseURL, "/"))] = true
		}
	}
	cleanBase := strings.TrimRight(baseURL, "/")
	rep := MigrateReport{App: "prowlarr", DryRun: dryRun}
	var added []int64
	found, err := streamJSONArray(ctx, io.LimitReader(resp.Body, maxBridgeStreamBytes), maxBridgeProwlarrItems, func(it prowlarrItem) error {
		if it.ID <= 0 || !it.Enable {
			rep.Skipped++
			rep.Disabled++
			return nil
		}
		proto := "torznab"
		if strings.EqualFold(it.Protocol, "usenet") {
			proto = "newznab"
		}
		// Route through Prowlarr's native Newznab/Torznab proxy ({prowlarr}/{id}) with Prowlarr's API key.
		proxyURL := fmt.Sprintf("%s/%d", cleanBase, it.ID)
		if existing[strings.ToLower(proxyURL)] || existing[strings.ToLower(proxyURL+"/api")] {
			rep.Skipped++
			rep.Existing++
			return nil
		}
		if dryRun {
			rep.Imported++
			return nil
		}
		ix, err := s.indexers.Add(ctx, indexers.AddIndexerInput{
			Name:     it.Name,
			Protocol: proto,
			BaseURL:  proxyURL,
			APIKey:   apiKey,
		})
		if err != nil {
			rep.Skipped++
			if errors.Is(err, indexers.ErrDuplicateIndexer) {
				rep.Existing++
				return nil
			}
			if len(rep.SkipReasons) < 8 {
				msg := err.Error()
				if apiKey != "" {
					msg = strings.ReplaceAll(msg, apiKey, "***")
				}
				rep.SkipReasons = append(rep.SkipReasons, fmt.Sprintf("%s: %s", it.Name, msg))
			}
		} else {
			rep.Imported++
			added = append(added, ix.ID)
		}
		return nil
	})
	rep.Found = found
	if !dryRun && len(added) > 0 {
		s.rememberUndo("prowlarr", nil, added, err != nil)
		rep.CanUndo = true
	}
	if err != nil {
		return rep, err
	}
	return rep, nil
}

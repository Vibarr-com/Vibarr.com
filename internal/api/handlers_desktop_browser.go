package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	desktopBrowserNamespace = "desktop"
	desktopBrowserKey       = "browser"
)

// DesktopBrowserConfig stores the owner's optional Desktop Mode browser engine settings.
type DesktopBrowserConfig struct {
	Engine    string `json:"engine"`     // none | firefox | chromium
	StreamURL string `json:"stream_url"` // optional external/sidecar live browser stream URL
	HomeURL   string `json:"home_url"`   // optional default landing URL
}

func defaultDesktopBrowserConfig() DesktopBrowserConfig {
	return DesktopBrowserConfig{
		Engine:  "none",
		HomeURL: "https://duckduckgo.com",
	}
}

func validateDesktopBrowserURL(raw string, allowEmpty bool) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		if allowEmpty {
			return "", nil
		}
		return "", errors.New("URL is required")
	}
	if len(s) > 512 || strings.ContainsAny(s, " \t\r\n") {
		return "", errors.New("URL is invalid or too long")
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("only http:// or https:// URLs are allowed")
	}
	if u.User != nil {
		return "", errors.New("embedded credentials in browser URLs are not allowed")
	}
	return u.String(), nil
}

func (s *Server) desktopBrowserDataDir() string {
	base := ""
	if s.cfg != nil && strings.TrimSpace(s.cfg.ConfigDir) != "" {
		base = s.cfg.ConfigDir
	}
	if base == "" {
		return ""
	}
	return filepath.Join(base, "browser")
}

func (s *Server) isDesktopModeBlocked(ctx context.Context) bool {
	if s.cfg != nil && s.cfg.Features.DisableDesktop {
		return true
	}
	var raw string
	if err := s.db.ReadMain().QueryRowContext(
		ctx,
		`SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'desktop_locked_off'`,
	).Scan(&raw); err == nil && strings.TrimSpace(raw) == "true" {
		return true
	}
	return false
}

func (s *Server) loadDesktopBrowserConfig(ctx context.Context) DesktopBrowserConfig {
	cfg := defaultDesktopBrowserConfig()
	var raw string
	if err := s.db.ReadMain().QueryRowContext(
		ctx,
		`SELECT value_json FROM settings WHERE namespace = ? AND key = ?`,
		desktopBrowserNamespace, desktopBrowserKey,
	).Scan(&raw); err == nil && raw != "" {
		_ = json.Unmarshal([]byte(raw), &cfg)
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Engine)) {
	case "firefox", "chromium":
		cfg.Engine = strings.ToLower(strings.TrimSpace(cfg.Engine))
	default:
		cfg.Engine = "none"
	}
	if v, err := validateDesktopBrowserURL(cfg.StreamURL, true); err == nil {
		cfg.StreamURL = v
	} else {
		cfg.StreamURL = ""
	}
	if v, err := validateDesktopBrowserURL(cfg.HomeURL, true); err == nil && v != "" {
		cfg.HomeURL = v
	} else {
		cfg.HomeURL = "https://duckduckgo.com"
	}
	return cfg
}

func (s *Server) saveDesktopBrowserConfig(ctx context.Context, cfg DesktopBrowserConfig) error {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = s.db.Main.ExecContext(ctx, `
		INSERT INTO settings(namespace, key, value_json, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
	`, desktopBrowserNamespace, desktopBrowserKey, string(raw), now)
	return err
}

// dirSizeSafe computes total bytes inside dir without following symlinks and capped at 2500 entries.
func dirSizeSafe(dir string) (exists bool, total int64) {
	if dir == "" {
		return false, 0
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return false, 0
	}
	count := 0
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		count++
		if count > 2500 {
			return filepath.SkipAll
		}
		if !d.IsDir() {
			if info, ierr := d.Info(); ierr == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return true, total
}

func (s *Server) desktopBrowserStatusBody(ctx context.Context, cfg DesktopBrowserConfig) map[string]any {
	envURL, _ := validateDesktopBrowserURL(os.Getenv("VIBARR_BROWSER_URL"), true)
	effectiveURL := cfg.StreamURL
	if effectiveURL == "" {
		effectiveURL = envURL
	}
	dataDir := s.desktopBrowserDataDir()
	exists, sizeBytes := dirSizeSafe(dataDir)
	rtStatus := s.desktopBrowser.Status()
	builtinReady := rtStatus.State == "ready" && rtStatus.BinaryPath != ""
	return map[string]any{
		"config":         cfg,
		"env_stream_url": envURL,
		"effective_url":  effectiveURL,
		"connected":      effectiveURL != "" || builtinReady,
		"builtin_ready":  builtinReady,
		"runtime":        rtStatus,
		"running":        s.desktopBrowser.Running(),
		"installed":      builtinReady || cfg.Engine != "none" || effectiveURL != "" || exists,
		"data_dir":       dataDir,
		"profile_exists": exists,
		"profile_bytes":  sizeBytes,
	}
}

// ShutdownDesktopBrowser stops any active headless browser child process cleanly.
func (s *Server) ShutdownDesktopBrowser() {
	if s.desktopBrowser != nil {
		s.desktopBrowser.Shutdown()
	}
}

func (s *Server) handleInstallDesktopBrowser(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireInteractiveOwnerSession(w, r); !ok {
		return
	}
	if s.isDesktopModeBlocked(r.Context()) {
		writeError(w, http.StatusForbidden, "Desktop Mode is disabled by server configuration.")
		return
	}
	st, err := s.desktopBrowser.StartInstall()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	cfg := s.loadDesktopBrowserConfig(r.Context())
	if cfg.Engine == "none" {
		cfg.Engine = "chromium"
		_ = s.saveDesktopBrowserConfig(r.Context(), cfg)
	}
	resp := s.desktopBrowserStatusBody(r.Context(), cfg)
	resp["runtime"] = st
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleUninstallDesktopBrowser(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireInteractiveOwnerSession(w, r); !ok {
		return
	}
	if s.isDesktopModeBlocked(r.Context()) {
		writeError(w, http.StatusForbidden, "Desktop Mode is disabled by server configuration.")
		return
	}
	var in struct {
		RemoveProfile bool `json:"remove_profile"`
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		_ = json.NewDecoder(r.Body).Decode(&in)
	}
	_ = s.desktopBrowser.Uninstall(in.RemoveProfile)
	cfg := defaultDesktopBrowserConfig()
	_ = s.saveDesktopBrowserConfig(r.Context(), cfg)
	writeJSON(w, http.StatusOK, s.desktopBrowserStatusBody(r.Context(), cfg))
}

func (s *Server) handleStopDesktopBrowser(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireInteractiveOwnerSession(w, r); !ok {
		return
	}
	if s.isDesktopModeBlocked(r.Context()) {
		writeError(w, http.StatusForbidden, "Desktop Mode is disabled by server configuration.")
		return
	}
	s.desktopBrowser.StopSession()
	cfg := s.loadDesktopBrowserConfig(r.Context())
	writeJSON(w, http.StatusOK, s.desktopBrowserStatusBody(r.Context(), cfg))
}

func (s *Server) isTrustedWSOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return false
	}
	normOrigin := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
	if s.hosting != nil {
		hc := s.hosting.getConfig()
		for _, trusted := range hc.TrustedOrigins {
			if strings.EqualFold(strings.TrimRight(strings.TrimSpace(trusted), "/"), normOrigin) {
				return true
			}
		}
	}
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "same-origin" && sfs != "none" {
		return false
	}
	wantScheme := "http"
	// Same HTTPS rule as the sign-in cookie, so every proxy the app works behind works here too.
	if r.TLS != nil || (s.hosting != nil && (s.hosting.isTrustedPeer(r) || (s.hosting.edge != nil && s.hosting.edge.vouchesForwardedProto(r))) && forwardedProtoIsHTTPS(r)) {
		wantScheme = "https"
	}
	return strings.EqualFold(u.Scheme, wantScheme) && strings.EqualFold(u.Host, strings.TrimSpace(r.Host))
}

func (s *Server) handleDesktopBrowserWS(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireInteractiveOwnerSession(w, r); !ok {
		return
	}
	if s.isDesktopModeBlocked(r.Context()) {
		writeError(w, http.StatusForbidden, "Desktop Mode is disabled by server configuration.")
		return
	}
	if !s.isTrustedWSOrigin(r) {
		writeError(w, http.StatusForbidden, "Cross-origin WebSocket connection rejected.")
		return
	}
	cfg := s.loadDesktopBrowserConfig(r.Context())
	s.desktopBrowser.ServeWSWithAuth(w, r, cfg.HomeURL, func() bool {
		doneOp, ok := s.maint.TryBeginOp()
		if !ok {
			return false
		}
		defer doneOp()
		if s.isDesktopModeBlocked(context.Background()) {
			return false
		}
		return s.streamStillAuthorized(r, true, "owner")
	})
}

func (s *Server) handleGetDesktopBrowser(w http.ResponseWriter, r *http.Request) {
	if s.isDesktopModeBlocked(r.Context()) {
		writeError(w, http.StatusForbidden, "Desktop Mode is disabled by server configuration.")
		return
	}
	cfg := s.loadDesktopBrowserConfig(r.Context())
	writeJSON(w, http.StatusOK, s.desktopBrowserStatusBody(r.Context(), cfg))
}

func (s *Server) handlePutDesktopBrowser(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireInteractiveOwnerSession(w, r); !ok {
		return
	}
	if s.isDesktopModeBlocked(r.Context()) {
		writeError(w, http.StatusForbidden, "Desktop Mode is disabled by server configuration.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var in DesktopBrowserConfig
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid browser settings payload")
		return
	}
	eng := strings.ToLower(strings.TrimSpace(in.Engine))
	switch eng {
	case "", "none", "firefox", "chromium":
		if eng == "" {
			eng = "none"
		}
	default:
		writeError(w, http.StatusBadRequest, "engine must be none, firefox, or chromium")
		return
	}
	streamURL, err := validateDesktopBrowserURL(in.StreamURL, true)
	if err != nil {
		writeError(w, http.StatusBadRequest, "stream_url: "+err.Error())
		return
	}
	homeURL, err := validateDesktopBrowserURL(in.HomeURL, true)
	if err != nil {
		writeError(w, http.StatusBadRequest, "home_url: "+err.Error())
		return
	}
	if homeURL == "" {
		homeURL = "https://duckduckgo.com"
	}
	cfg := DesktopBrowserConfig{
		Engine:    eng,
		StreamURL: streamURL,
		HomeURL:   homeURL,
	}
	if err := s.saveDesktopBrowserConfig(r.Context(), cfg); err != nil {
		writeError(w, http.StatusInternalServerError, "could not save browser settings")
		return
	}
	// Ensure dedicated isolated browser data folder exists with strict owner permissions when enabled.
	if eng != "none" || streamURL != "" {
		if dir := s.desktopBrowserDataDir(); dir != "" {
			_ = os.MkdirAll(dir, 0o700)
		}
	}
	writeJSON(w, http.StatusOK, s.desktopBrowserStatusBody(r.Context(), cfg))
}

// isBrowserHistoryTarget matches only browsing history, caches, and cookies while preserving profile setup.
func isBrowserHistoryTarget(name string) bool {
	low := strings.ToLower(name)
	switch low {
	case "cache", "cache2", "code cache", "gpucache", "shadercache", "dawncache",
		"history", "history-journal", "visited links", "top sites", "top sites-journal",
		"cookies", "cookies-journal", "cookies.sqlite", "cookies.sqlite-wal", "cookies.sqlite-shm",
		"places.sqlite", "places.sqlite-wal", "places.sqlite-shm",
		"sessionstore.jsonlz4", "sessionstore-backups", "sessions", "favicons", "favicons-journal":
		return true
	}
	return strings.HasPrefix(low, "history-") || strings.HasPrefix(low, "cookies-")
}

func (s *Server) handleClearDesktopBrowserHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireInteractiveOwnerSession(w, r); !ok {
		return
	}
	if s.isDesktopModeBlocked(r.Context()) {
		writeError(w, http.StatusForbidden, "Desktop Mode is disabled by server configuration.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var in struct {
		Mode string `json:"mode"` // "history" (keep setup) | "all" (full reset)
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&in)
	}
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode == "" {
		mode = "history"
	}
	if mode != "history" && mode != "all" {
		writeError(w, http.StatusBadRequest, "mode must be history or all")
		return
	}
	if s.desktopBrowser != nil {
		if s.desktopBrowser.Installing() {
			writeError(w, http.StatusConflict, "Wait for the built-in browser install to finish before clearing browser data.")
			return
		}
		// Stop the running browser first so Chromium cannot flush in-memory cookies/history back to disk.
		s.desktopBrowser.StopSession()
	}

	dir := s.desktopBrowserDataDir()
	removed := 0
	if dir != "" {
		if fi, err := os.Lstat(dir); err == nil && fi.IsDir() && fi.Mode()&os.ModeSymlink == 0 {
			if mode == "all" {
				if entries, rerr := os.ReadDir(dir); rerr == nil {
					for _, ent := range entries {
						p := filepath.Join(dir, ent.Name())
						if os.RemoveAll(p) == nil {
							removed++
						}
					}
				}
				_ = os.Remove(dir)
				_ = s.saveDesktopBrowserConfig(r.Context(), defaultDesktopBrowserConfig())
			} else {
				var targets []string
				_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
					if err != nil || p == dir {
						return nil
					}
					if d.Type()&os.ModeSymlink != 0 {
						if d.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					if isBrowserHistoryTarget(d.Name()) {
						targets = append(targets, p)
						if d.IsDir() {
							return filepath.SkipDir
						}
					}
					return nil
				})
				for _, target := range targets {
					if os.RemoveAll(target) == nil {
						removed++
					}
				}
			}
		}
	}

	cfg := s.loadDesktopBrowserConfig(r.Context())
	resp := s.desktopBrowserStatusBody(r.Context(), cfg)
	resp["mode"] = mode
	resp["removed_count"] = removed
	writeJSON(w, http.StatusOK, resp)
}

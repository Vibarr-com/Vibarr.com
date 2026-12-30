package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/player"
)

const (
	externalPlayerTokenPrefix = "vbrext1."
	externalPlayerTokenParam  = "tok"
	externalPlayerPurpose     = "external_stream"
	externalPlayerKeyLabel    = "external-player-signed-url-v1"
	externalPlayerMinTTL      = time.Minute
	externalPlayerDefaultTTL  = 6 * time.Hour
	externalPlayerMaxTTL      = 6 * time.Hour
	externalPlayerMaxTokenLen = 2048
)

var externalPlayerRecheckEvery = 30 * time.Second

var (
	errExternalPlayerTokenInvalid = errors.New("external playback link is invalid")
	errExternalPlayerTokenExpired = errors.New("external playback link has expired")
)

type externalPlayerClaims struct {
	UserID    int64  `json:"u"`
	Role      string `json:"r,omitempty"`
	SessionID string `json:"sid,omitempty"`
	Method    string `json:"am,omitempty"`
	APIKeyID  int64  `json:"ak,omitempty"`
	RootID    string `json:"k,omitempty"`
	RelPath   string `json:"p"`
	Title     string `json:"t,omitempty"`
	Purpose   string `json:"pur"`
	Exp       int64  `json:"e"`
}

type externalPlayerSignedContextKey struct{}

func externalPlayerRequestIsSigned(ctx context.Context) bool {
	v, _ := ctx.Value(externalPlayerSignedContextKey{}).(bool)
	return v
}

// RegisterExternalPlayerRoutes wires the external-player link minting and public-routed token
// playback/playlist endpoints onto the server's access-gated mux.
func (s *Server) RegisterExternalPlayerRoutes() {
	s.handleAuth("POST /api/v1/player/external-link", s.handleCreateExternalPlayerLink)
	s.handleToken("GET /api/v1/player/external-stream", s.handleExternalPlayerStream)
	s.handleToken("HEAD /api/v1/player/external-stream", s.handleExternalPlayerStream)
	s.handleToken("OPTIONS /api/v1/player/external-stream", s.handleExternalPlayerStream)
	s.handleToken("GET /api/v1/player/external-playlist.m3u", s.handleExternalPlayerPlaylist)
	s.handleToken("HEAD /api/v1/player/external-playlist.m3u", s.handleExternalPlayerPlaylist)
}

func (s *Server) externalPlayerSignedKey(ctx context.Context) ([]byte, error) {
	base, err := s.castHMACKey(ctx)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, base)
	_, _ = mac.Write([]byte(externalPlayerKeyLabel))
	return mac.Sum(nil), nil
}

func (s *Server) signExternalPlayerClaims(ctx context.Context, claims externalPlayerClaims) (string, error) {
	key, err := s.externalPlayerSignedKey(ctx)
	if err != nil {
		return "", err
	}
	var rawJSON bytes.Buffer
	enc := json.NewEncoder(&rawJSON)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(claims); err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(bytes.TrimSpace(rawJSON.Bytes()))
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(externalPlayerTokenPrefix + payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return externalPlayerTokenPrefix + payload + "." + sig, nil
}

func (s *Server) verifyExternalPlayerClaims(ctx context.Context, raw string, now time.Time) (externalPlayerClaims, error) {
	tok := strings.TrimSpace(raw)
	if !strings.HasPrefix(tok, externalPlayerTokenPrefix) || len(tok) > externalPlayerMaxTokenLen {
		return externalPlayerClaims{}, errExternalPlayerTokenInvalid
	}
	rest := strings.TrimPrefix(tok, externalPlayerTokenPrefix)
	dot := strings.IndexByte(rest, '.')
	if dot <= 0 || dot >= len(rest)-1 {
		return externalPlayerClaims{}, errExternalPlayerTokenInvalid
	}
	payload, sigStr := rest[:dot], rest[dot+1:]

	key, err := s.externalPlayerSignedKey(ctx)
	if err != nil {
		return externalPlayerClaims{}, errExternalPlayerTokenInvalid
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(externalPlayerTokenPrefix + payload))
	gotSig, err := base64.RawURLEncoding.DecodeString(sigStr)
	if err != nil || !hmac.Equal(gotSig, mac.Sum(nil)) {
		return externalPlayerClaims{}, errExternalPlayerTokenInvalid
	}

	rawJSON, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return externalPlayerClaims{}, errExternalPlayerTokenInvalid
	}
	var claims externalPlayerClaims
	if err := json.Unmarshal(rawJSON, &claims); err != nil {
		return externalPlayerClaims{}, errExternalPlayerTokenInvalid
	}
	if claims.UserID <= 0 || claims.Purpose != externalPlayerPurpose || strings.TrimSpace(claims.RelPath) == "" {
		return externalPlayerClaims{}, errExternalPlayerTokenInvalid
	}
	if claims.Exp <= now.Unix() {
		return externalPlayerClaims{}, errExternalPlayerTokenExpired
	}
	if claims.Exp > now.Add(externalPlayerMaxTTL+time.Minute).Unix() {
		return externalPlayerClaims{}, errExternalPlayerTokenInvalid
	}
	return claims, nil
}

func (s *Server) resolveExternalPlayerUser(ctx context.Context, r *http.Request, claims externalPlayerClaims) (*auth.User, error) {
	if err := s.castSignInStillValid(ctx, r, castTokenClaims{
		UserID:    claims.UserID,
		Role:      claims.Role,
		SessionID: claims.SessionID,
		Method:    claims.Method,
		APIKeyID:  claims.APIKeyID,
		RootID:    claims.RootID,
		Path:      claims.RelPath,
		Exp:       claims.Exp,
	}); err != nil {
		return nil, errors.New("the sign-in behind this external playback link is no longer valid")
	}

	var u auth.User
	var dis, autoApp int
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT id, username, role, weekly_quota, quota_period, max_streams, expires_at, auto_approve, max_rating, disabled FROM users WHERE id = ?",
		claims.UserID,
	).Scan(&u.ID, &u.Username, &u.Role, &u.WeeklyQuota, &u.QuotaPeriod, &u.MaxStreams, &u.ExpiresAt, &autoApp, &u.MaxRating, &dis)
	if err != nil || dis != 0 || auth.IsAccountExpired(u.Role, u.ExpiresAt) {
		return nil, errors.New("account is disabled or expired")
	}

	if claims.SessionID != "" {
		var sessExp string
		serr := s.db.ReadMain().QueryRowContext(ctx,
			"SELECT expires_at FROM sessions WHERE user_id = ? AND substr(token_hash, 1, 16) = ? LIMIT 1",
			u.ID, claims.SessionID,
		).Scan(&sessExp)
		if serr != nil {
			return nil, errors.New("session was revoked")
		}
		expT, perr := time.Parse(time.RFC3339Nano, sessExp)
		if perr != nil || !expT.After(time.Now().UTC()) {
			return nil, errors.New("session expired")
		}
	}

	u.QuotaPeriod = auth.NormalizeQuotaPeriod(u.QuotaPeriod)
	u.MaxStreams = auth.ClampMaxStreams(u.MaxStreams)
	u.AutoApprove = autoApp != 0 && u.Role != "kid"
	u.AuthMethod = "external_token"
	return &u, nil
}

func (s *Server) externalPlayerBaseURL(r *http.Request) string {
	scheme := "http"
	if r != nil && (r.TLS != nil || (s.hosting != nil && s.hosting.shouldUseSecureCookie(r, false))) {
		scheme = "https"
	}
	host := ""
	if r != nil {
		host = strings.TrimSpace(r.Host)
	}
	if !isPlainHostPort(host) {
		if s.cfg != nil && strings.TrimSpace(s.cfg.Host) != "" && s.cfg.Port > 0 {
			host = net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
		} else {
			host = "127.0.0.1:9705"
		}
	}
	base := ""
	if s.hosting != nil {
		base = strings.TrimRight(s.hosting.getConfig().BaseURL, "/")
	}
	return scheme + "://" + host + base
}

func sanitizeM3UTitle(title, fallbackName string) string {
	raw := strings.TrimSpace(title)
	if raw == "" {
		raw = strings.TrimSpace(fallbackName)
	}
	raw = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || r == utf8.RuneError {
			return ' '
		}
		return r
	}, raw))
	if len(raw) > 200 {
		raw = raw[:200]
		for !utf8.ValidString(raw) {
			raw = raw[:len(raw)-1]
		}
		raw = strings.TrimSpace(raw)
	}
	if raw == "" {
		return "Vibarr Stream"
	}
	return raw
}

func writeExternalPlayerHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

// handleCreateExternalPlayerLink mints a short-lived signed external-player token scoped to one
// user, one (root_id, rel_path), and the "external_stream" purpose (max TTL 6 hours).
func (s *Server) handleCreateExternalPlayerLink(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if watchRequestIsSigned(r.Context()) || externalPlayerRequestIsSigned(r.Context()) ||
		user.AuthMethod == "external_token" || user.AuthMethod == "cast_token" {
		writeError(w, http.StatusForbidden, "an external playback link cannot mint other links")
		return
	}

	var dbRole, dbExpiresAt string
	var dbDisabled int
	if err := s.db.ReadMain().QueryRowContext(r.Context(),
		"SELECT role, expires_at, disabled FROM users WHERE id = ?",
		user.ID,
	).Scan(&dbRole, &dbExpiresAt, &dbDisabled); err != nil || dbDisabled != 0 || auth.IsAccountExpired(dbRole, dbExpiresAt) {
		writeError(w, http.StatusUnauthorized, "account is disabled or expired")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var body struct {
		Path    string `json:"path"`
		RelPath string `json:"rel_path"`
		RootID  string `json:"root_id"`
		Title   string `json:"title"`
		TTLSec  int64  `json:"ttl_s"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	rel := strings.TrimSpace(body.Path)
	if rel == "" {
		rel = strings.TrimSpace(body.RelPath)
	}
	if rel == "" || len(rel) > 1024 {
		writeError(w, http.StatusBadRequest, "media file path is required")
		return
	}

	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return
	}

	ext := strings.ToLower(filepath.Ext(rel))
	if !player.IsVideoExt(ext) {
		writeError(w, http.StatusBadRequest, "only supported video files can be opened in an external player")
		return
	}
	normRel := normalizeRelPath(rel)
	if player.IsWorkFile(filepath.Base(normRel)) || player.IsTrashPath(normRel) {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}

	mediaDir, scope, status, rerr := s.progressRoot(r, body.RootID, normRel)
	if rerr != nil {
		writeError(w, status, rerr.Error())
		return
	}
	if !s.kidCanAccessFileIn(r.Context(), user, scope, rel) {
		writeError(w, http.StatusForbidden, "this media file is not on your allowlist")
		return
	}
	full, err := player.SafeResolve(mediaDir, rel)
	if err != nil {
		slog.Warn("external player media path rejected", "err", err)
		writeError(w, http.StatusForbidden, "media path not allowed")
		return
	}
	fi, err := os.Stat(full)
	if err != nil || !fi.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}

	ttl := externalPlayerDefaultTTL
	if body.TTLSec > 0 {
		if body.TTLSec > int64(externalPlayerMaxTTL/time.Second) {
			body.TTLSec = int64(externalPlayerMaxTTL / time.Second)
		}
		ttl = time.Duration(body.TTLSec) * time.Second
		if ttl < externalPlayerMinTTL {
			ttl = externalPlayerMinTTL
		}
	}

	claimRoot := strings.TrimSpace(body.RootID)
	if claimRoot == "" && scope != "" {
		claimRoot = string(scope)
	}
	var sessionID string
	if user.AuthMethod == "session" || user.AuthMethod == "pin_session" {
		if c, cerr := r.Cookie(auth.SessionCookieName); cerr == nil && c != nil {
			sessionID = castSessionPrefix(c.Value)
		}
	}

	displayTitle := sanitizeM3UTitle(body.Title, strings.TrimSuffix(fi.Name(), filepath.Ext(fi.Name())))
	expTime := time.Now().UTC().Add(ttl)
	tok, err := s.signExternalPlayerClaims(r.Context(), externalPlayerClaims{
		UserID:    user.ID,
		Role:      dbRole,
		SessionID: sessionID,
		Method:    user.AuthMethod,
		APIKeyID:  user.APIKeyID,
		RootID:    claimRoot,
		RelPath:   rel,
		Title:     displayTitle,
		Purpose:   externalPlayerPurpose,
		Exp:       expTime.Unix(),
	})
	if err != nil {
		logInternalWatchError("external-player sign", err)
		writeError(w, http.StatusInternalServerError, "could not prepare external playback link")
		return
	}
	if len(tok) > externalPlayerMaxTokenLen {
		writeError(w, http.StatusBadRequest, "this file's path is too long for an external playback link")
		return
	}

	qTok := url.QueryEscape(tok)
	streamPath := "/api/v1/player/external-stream?" + externalPlayerTokenParam + "=" + qTok
	m3uPath := "/api/v1/player/external-playlist.m3u?" + externalPlayerTokenParam + "=" + qTok
	fullBase := s.externalPlayerBaseURL(r)
	fullStreamURL := fullBase + streamPath
	fullM3UURL := fullBase + m3uPath
	escapedFullStream := url.QueryEscape(fullStreamURL)

	writeJSON(w, http.StatusOK, map[string]any{
		"stream_url":      streamPath,
		"full_stream_url": fullStreamURL,
		"m3u_url":         m3uPath,
		"full_m3u_url":    fullM3UURL,
		"expires_at":      expTime.Format(time.RFC3339),
		"ttl_s":           int64(ttl / time.Second),
		"vlc_url":         "vlc://" + fullStreamURL,
		"infuse_url":      "infuse://x-callback-url/play?url=" + escapedFullStream,
		"iina_url":        "iina://weblink?url=" + escapedFullStream,
		"mpv_url":         "mpv://" + fullStreamURL,
	})
}

func (s *Server) validateExternalPlayerTarget(w http.ResponseWriter, r *http.Request) (*auth.User, externalPlayerClaims, string, os.FileInfo, library.RootID, bool) {
	claims, err := s.verifyExternalPlayerClaims(r.Context(), r.URL.Query().Get(externalPlayerTokenParam), time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return nil, externalPlayerClaims{}, "", nil, "", false
	}

	user, err := s.resolveExternalPlayerUser(r.Context(), r, claims)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return nil, externalPlayerClaims{}, "", nil, "", false
	}

	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return nil, externalPlayerClaims{}, "", nil, "", false
	}

	normRel := normalizeRelPath(claims.RelPath)
	if !player.IsVideoExt(filepath.Ext(claims.RelPath)) || player.IsWorkFile(filepath.Base(normRel)) || player.IsTrashPath(normRel) {
		writeError(w, http.StatusBadRequest, "invalid external playback media path")
		return nil, externalPlayerClaims{}, "", nil, "", false
	}

	var (
		mediaDir string
		scope    library.RootID
		status   int
		rerr     error
	)
	mediaDir, scope, status, rerr = s.progressRoot(r, claims.RootID, normRel)
	if rerr != nil {
		writeError(w, status, rerr.Error())
		return nil, externalPlayerClaims{}, "", nil, "", false
	}
	if !s.kidCanAccessFileIn(r.Context(), user, scope, claims.RelPath) {
		writeError(w, http.StatusForbidden, "this media file is not on your allowlist")
		return nil, externalPlayerClaims{}, "", nil, "", false
	}

	full, err := player.SafeResolve(mediaDir, claims.RelPath)
	if err != nil {
		slog.Warn("external stream media path rejected", "err", err)
		writeError(w, http.StatusForbidden, "media path not allowed")
		return nil, externalPlayerClaims{}, "", nil, "", false
	}
	fi, err := os.Stat(full)
	if err != nil || !fi.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "media file not found")
		return nil, externalPlayerClaims{}, "", nil, "", false
	}
	return user, claims, full, fi, scope, true
}

// endExternalPlayerStreamOnRevoke re-checks the sign-in and playback policy while a stream runs,
// because an outside player holds one long request open and never comes back to be refused.
// The write deadline ends a response a paused player has stopped reading.
func (s *Server) endExternalPlayerStreamOnRevoke(ctx context.Context, cancel context.CancelFunc, w http.ResponseWriter, r *http.Request, claims externalPlayerClaims) func() {
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		tick := time.NewTicker(externalPlayerRecheckEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			user, err := s.resolveExternalPlayerUser(ctx, r, claims)
			if err == nil {
				if blocked, _, _, _ := s.CheckPlaybackPolicy(ctx, user); !blocked {
					continue
				}
			}
			if ctx.Err() == nil {
				cancel()
				_ = http.NewResponseController(w).SetWriteDeadline(time.Now())
			}
			return
		}
	}()
	return func() {
		cancel()
		<-exited
	}
}

func (s *Server) handleExternalPlayerStream(w http.ResponseWriter, r *http.Request) {
	writeExternalPlayerHeaders(w)
	if r.Method == http.MethodOptions {
		w.Header().Set("Allow", "GET, HEAD, OPTIONS")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD, OPTIONS")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	user, claims, full, fi, scope, ok := s.validateExternalPlayerTarget(w, r)
	if !ok {
		return
	}
	if stopped, stopMsg := s.directStreamStopReason(user.ID, string(scope), claims.RelPath); stopped {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error":   "stream stopped by server owner",
			"detail":  "stream stopped by server owner",
			"code":    "stream_terminated",
			"message": stopMsg,
		})
		return
	}

	releaseSlot, acquired := s.acquirePlayerStreamSlot(user)
	if !acquired {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "too many concurrent streams")
		return
	}
	defer releaseSlot()

	f, err := os.Open(full)
	if err != nil {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}
	defer f.Close()

	if ct := player.VideoContentType(filepath.Ext(fi.Name())); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	streamCtx, releaseWatch := s.beginDirectWatchStream(w, r, user, string(scope), claims.RelPath, "")
	defer releaseWatch()
	liveCtx, endLive := context.WithCancel(streamCtx)
	defer s.endExternalPlayerStreamOnRevoke(liveCtx, endLive, w, r, claims)()
	defer s.endStreamOnMaintenance(w)()
	http.ServeContent(w, r, fi.Name(), fi.ModTime(), &ctxReadSeeker{ctx: liveCtx, rs: f})
}

func (s *Server) handleExternalPlayerPlaylist(w http.ResponseWriter, r *http.Request) {
	writeExternalPlayerHeaders(w)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	_, claims, _, fi, _, ok := s.validateExternalPlayerTarget(w, r)
	if !ok {
		return
	}

	rawTok := strings.TrimSpace(r.URL.Query().Get(externalPlayerTokenParam))
	streamURL := s.externalPlayerBaseURL(r) + "/api/v1/player/external-stream?" + externalPlayerTokenParam + "=" + url.QueryEscape(rawTok)
	title := sanitizeM3UTitle(claims.Title, strings.TrimSuffix(fi.Name(), filepath.Ext(fi.Name())))
	playlist := "#EXTM3U\n#EXTINF:-1," + title + "\n" + streamURL + "\n"

	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Content-Disposition", `inline; filename="vibarr-stream.m3u"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(playlist)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(playlist))
}

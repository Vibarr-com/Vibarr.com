package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/procutil"
)

const (
	castTokenPrefix = "vbrct1."
	castTokenTTL    = 6 * time.Hour
	castHMACKeyAAD  = "security.cast_token_hmac_key"
)

type castTokenClaims struct {
	UserID    int64   `json:"u"`
	Role      string  `json:"r"`
	SessionID string  `json:"sid,omitempty"`
	Method    string  `json:"am,omitempty"` // how the person who made the link was signed in
	APIKeyID  int64   `json:"ak,omitempty"`
	RootID    string  `json:"k,omitempty"`
	Path      string  `json:"p"`
	Subtitle  string  `json:"s,omitempty"`
	OffsetMs  int64   `json:"o,omitempty"`
	Remux     bool    `json:"m,omitempty"`
	SeekS     float64 `json:"ss,omitempty"` // remux only: where in the film the stream begins
	Audio     int     `json:"a,omitempty"`  // remux only: stream index in the file, 0 for the first audio track
	Exp       int64   `json:"e"`
}

func castSessionPrefix(rawToken string) string {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:8])
}

func (s *Server) castHMACKey(ctx context.Context) ([]byte, error) {
	var raw string
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'security' AND key = 'cast_token_hmac_key'",
	).Scan(&raw)
	if err == nil && strings.TrimSpace(raw) != "" {
		var sealed string
		if json.Unmarshal([]byte(raw), &sealed) == nil && sealed != "" {
			if plain, derr := s.db.DecryptSecret(castHMACKeyAAD, sealed); derr == nil {
				if kb, berr := base64.RawURLEncoding.DecodeString(plain); berr == nil && len(kb) == 32 {
					return kb, nil
				}
			}
		}
	}

	var kb [32]byte
	if _, err := rand.Read(kb[:]); err != nil {
		return nil, err
	}
	sealed := s.db.EncryptSecret(castHMACKeyAAD, base64.RawURLEncoding.EncodeToString(kb[:]))
	valJSON, err := json.Marshal(sealed)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		// Re-check inside write tx so concurrent first callers agree on one key.
		var existing string
		if tx.QueryRowContext(ctx,
			"SELECT value_json FROM settings WHERE namespace = 'security' AND key = 'cast_token_hmac_key'",
		).Scan(&existing) == nil && existing != "" {
			var s2 string
			if json.Unmarshal([]byte(existing), &s2) == nil {
				if plain, derr := s.db.DecryptSecret(castHMACKeyAAD, s2); derr == nil {
					if k2, berr := base64.RawURLEncoding.DecodeString(plain); berr == nil && len(k2) == 32 {
						copy(kb[:], k2)
						return nil
					}
				}
			}
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('security', 'cast_token_hmac_key', ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			string(valJSON), now,
		)
		return err
	}); err != nil {
		return nil, err
	}
	return kb[:], nil
}

func (s *Server) signCastToken(ctx context.Context, claims castTokenClaims) (string, error) {
	key, err := s.castHMACKey(ctx)
	if err != nil {
		return "", err
	}
	rawJSON, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(rawJSON)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(castTokenPrefix + payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return castTokenPrefix + payload + "." + sig, nil
}

func (s *Server) verifyCastToken(ctx context.Context, raw string) (castTokenClaims, error) {
	tok := strings.TrimSpace(raw)
	if !strings.HasPrefix(tok, castTokenPrefix) || len(tok) > 2048 {
		return castTokenClaims{}, errors.New("invalid cast token")
	}
	rest := strings.TrimPrefix(tok, castTokenPrefix)
	dot := strings.IndexByte(rest, '.')
	if dot <= 0 || dot >= len(rest)-1 {
		return castTokenClaims{}, errors.New("malformed cast token")
	}
	payload, sigStr := rest[:dot], rest[dot+1:]
	key, err := s.castHMACKey(ctx)
	if err != nil {
		return castTokenClaims{}, errors.New("cast verification unavailable")
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(castTokenPrefix + payload))
	wantSig := mac.Sum(nil)
	gotSig, err := base64.RawURLEncoding.DecodeString(sigStr)
	if err != nil || !hmac.Equal(gotSig, wantSig) {
		return castTokenClaims{}, errors.New("invalid cast token signature")
	}
	rawJSON, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return castTokenClaims{}, errors.New("invalid cast token payload")
	}
	var claims castTokenClaims
	if err := json.Unmarshal(rawJSON, &claims); err != nil {
		return castTokenClaims{}, errors.New("corrupt cast token")
	}
	if claims.Exp <= time.Now().UTC().Unix() {
		return castTokenClaims{}, errors.New("cast token expired")
	}
	if strings.TrimSpace(claims.Path) == "" {
		return castTokenClaims{}, errors.New("cast token missing media path")
	}
	return claims, nil
}

// castSignInStillValid checks that the way the link's maker was signed in would still let them in.
// Links made from a browser session are checked against that session in resolveCastUser.
func (s *Server) castSignInStillValid(ctx context.Context, r *http.Request, claims castTokenClaims) error {
	switch claims.Method {
	case "session", "pin_session", "": // links made by an earlier version carry no method
		if claims.SessionID != "" {
			return nil
		}
	case "local_bypass":
		// Not isDirectLocalLANRequest: a cast receiver sends its own app's address as Origin.
		if s.getAuthMode() == "local_bypass" && isDirectLocalLAN(r) && !peerIsThisMachine(r) && s.isAllowedDirectHost(r) {
			return nil
		}
		return errors.New("this cast link only works on the home network while home-network sign-in is on")
	case "no_auth":
		if s.getAuthMode() == "no_auth" && s.isAllowedDirectHost(r) {
			return nil
		}
	case "api_key":
		var one int
		if s.db.ReadMain().QueryRowContext(ctx,
			"SELECT 1 FROM api_keys WHERE id = ? AND user_id = ?", claims.APIKeyID, claims.UserID,
		).Scan(&one) == nil {
			return nil
		}
		return errors.New("the API key behind this cast link was revoked")
	case "proxy":
		if s.getAuthMode() == "proxy_auth" && os.Getenv("VIBARR_DISABLE_PROXY_AUTH") != "1" {
			return nil
		}
	case "cloudflare_access":
		if s.cloudflareStillMaps(claims.UserID) {
			return nil
		}
	}
	return errors.New("the sign-in behind this cast link is no longer valid")
}

// cloudflareStillMaps reports whether Cloudflare sign-in is on and still leads to this account.
func (s *Server) cloudflareStillMaps(userID int64) bool {
	c := s.cloudflare
	if c == nil || c.disabled {
		return false
	}
	cfg, verifier, _ := c.snapshot()
	if !cfg.IdentityLogin || verifier == nil {
		return false
	}
	for _, m := range cfg.IdentityMap {
		if m.UserID == userID {
			return true
		}
	}
	return false
}

// resolveCastUser re-verifies the user embedded in a cast token against live DB state so disabled,
// expired, or revoked accounts lose cast playback immediately.
func (s *Server) resolveCastUser(ctx context.Context, r *http.Request, claims castTokenClaims) (*auth.User, error) {
	if err := s.castSignInStillValid(ctx, r, claims); err != nil {
		return nil, err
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
			return nil, errors.New("cast session was revoked")
		}
		expT, perr := time.Parse(time.RFC3339Nano, sessExp)
		if perr != nil || !expT.After(time.Now().UTC()) {
			return nil, errors.New("cast session expired")
		}
	}
	u.QuotaPeriod = auth.NormalizeQuotaPeriod(u.QuotaPeriod)
	u.MaxStreams = auth.ClampMaxStreams(u.MaxStreams)
	u.AutoApprove = autoApp != 0 && u.Role != "kid"
	u.AuthMethod = "cast_token"
	return &u, nil
}

func writeCastCORSHeaders(w http.ResponseWriter) {
	// Chromecast and AirPlay receivers fetch media directly without browser cookies.
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Range, Content-Type")
	w.Header().Set("Access-Control-Expose-Headers", "Content-Length, Content-Range, Accept-Ranges, Content-Type")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
}

// handleCreateCastToken mints a scoped, time-limited single-file HMAC token for AirPlay and Chromecast.
func (s *Server) handleCreateCastToken(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var body struct {
		Path     string  `json:"path"`
		RootID   string  `json:"root_id"`
		Subtitle string  `json:"subtitle"`
		OffsetMs int64   `json:"offset_ms"`
		StartS   float64 `json:"start_s"`
		Audio    int     `json:"audio_stream"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if strings.TrimSpace(body.Path) != "" {
		if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
			writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
			return
		}
	}
	rel := strings.TrimSpace(body.Path)
	ext := strings.ToLower(filepath.Ext(rel))
	if !player.IsVideoExt(ext) {
		writeError(w, http.StatusBadRequest, "only supported video files can be cast")
		return
	}
	if player.IsWorkFile(filepath.Base(normalizeRelPath(rel))) {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}
	mediaDir, scope, status, rerr := s.progressRoot(r, body.RootID, normalizeRelPath(rel))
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
		slog.Warn("cast session media path rejected", "err", err)
		writeError(w, http.StatusForbidden, "media path not allowed")
		return
	}
	fi, err := os.Stat(full)
	if err != nil || !fi.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}

	sub := strings.TrimSpace(body.Subtitle)
	if sub != "" {
		if strings.HasPrefix(sub, "embedded:") {
			idx, perr := strconv.Atoi(strings.TrimPrefix(sub, "embedded:"))
			if perr != nil || idx < 0 || idx > 128 {
				writeError(w, http.StatusBadRequest, "invalid embedded subtitle stream index")
				return
			}
		} else {
			subExt := strings.ToLower(filepath.Ext(sub))
			if subExt != ".vtt" && subExt != ".srt" {
				writeError(w, http.StatusBadRequest, "unsupported subtitle format")
				return
			}
			if !s.kidCanAccessSubtitleSiblingIn(r.Context(), user, scope, mediaDir, sub) {
				writeError(w, http.StatusForbidden, "this subtitle is not on your allowlist")
				return
			}
			if _, serr := player.SafeResolve(mediaDir, sub); serr != nil {
				slog.Warn("cast session subtitle path rejected", "err", serr)
				writeError(w, http.StatusForbidden, "subtitle path not allowed")
				return
			}
		}
	}

	offsetMs := body.OffsetMs
	if offsetMs < -30000 {
		offsetMs = -30000
	}
	if offsetMs > 30000 {
		offsetMs = 30000
	}

	// Apple TV AirPlay & Chromecast expect MP4/fMP4; remux MKV/WebM on the fly when FFmpeg is available.
	remux := (ext == ".mkv" || ext == ".webm") && hasFFmpegBinary()
	contentType := player.VideoContentType(ext)
	if remux {
		contentType = "video/mp4"
	}
	// A remuxed stream cannot be seeked by the TV, so it begins at the viewer's place by itself.
	var startS, seekS float64
	audio := 0
	if remux {
		startS, seekS = player.CopySeek(r.Context(), full, min(max(body.StartS, 0), 86400))
		offsetMs -= int64(startS * 1000)
		if body.Audio > 0 && body.Audio <= 128 {
			audio = body.Audio
		}
	}
	expTime := time.Now().UTC().Add(castTokenTTL)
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
	claims := castTokenClaims{
		UserID:    user.ID,
		Role:      user.Role,
		SessionID: sessionID,
		Method:    user.AuthMethod,
		APIKeyID:  user.APIKeyID,
		RootID:    claimRoot,
		Path:      rel,
		Subtitle:  sub,
		OffsetMs:  offsetMs,
		Remux:     remux,
		SeekS:     seekS,
		Audio:     audio,
		Exp:       expTime.Unix(),
	}
	tok, err := s.signCastToken(r.Context(), claims)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not create cast token")
		return
	}

	qTok := url.QueryEscape(tok)
	streamURL := "/api/v1/player/cast/stream?ct=" + qTok
	subURL := ""
	if sub != "" {
		subURL = "/api/v1/player/cast/subtitle?ct=" + qTok
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"stream_url":   streamURL,
		"subtitle_url": subURL,
		"content_type": contentType,
		"remuxed":      remux,
		"start_s":      startS,
		"expires_at":   expTime.Format(time.RFC3339),
	})
}

// endCastStreamOnRevoke periodically re-verifies the cast token's user/session and playback policy
// while a cast stream is active, cancelling the stream and forcing a write deadline on revocation.
func (s *Server) endCastStreamOnRevoke(ctx context.Context, cancel context.CancelFunc, w http.ResponseWriter, r *http.Request, claims castTokenClaims) func() {
	every := playbackPolicyRecheck
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			user, err := s.resolveCastUser(ctx, r, claims)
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

func (s *Server) handleCastStream(w http.ResponseWriter, r *http.Request) {
	writeCastCORSHeaders(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	claims, err := s.verifyCastToken(r.Context(), r.URL.Query().Get("ct"))
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	user, err := s.resolveCastUser(r.Context(), r, claims)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return
	}
	if !player.IsVideoExt(filepath.Ext(claims.Path)) || player.IsWorkFile(filepath.Base(normalizeRelPath(claims.Path))) {
		writeError(w, http.StatusBadRequest, "invalid cast media path")
		return
	}
	mediaDir, scope, status, rerr := s.progressRoot(r, claims.RootID, normalizeRelPath(claims.Path))
	if rerr != nil {
		writeError(w, status, rerr.Error())
		return
	}
	if !s.kidCanAccessFileIn(r.Context(), user, scope, claims.Path) {
		writeError(w, http.StatusForbidden, "this media file is not on your allowlist")
		return
	}
	full, err := player.SafeResolve(mediaDir, claims.Path)
	if err != nil {
		slog.Warn("cast stream media path rejected", "err", err)
		writeError(w, http.StatusForbidden, "media path not allowed")
		return
	}
	if s.isDirectStreamStopped(user.ID, string(scope), claims.Path) {
		writeError(w, http.StatusForbidden, "playback stream was stopped by the server owner")
		return
	}
	fi, err := os.Stat(full)
	if err != nil || !fi.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}

	releaseSlot, ok := s.acquirePlayerStreamSlot(user)
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "too many concurrent streams")
		return
	}
	defer releaseSlot()

	if claims.Remux && hasFFmpegBinary() {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Type", "video/mp4")
			w.WriteHeader(http.StatusOK)
			return
		}
		if s.remuxSem != nil {
			select {
			case s.remuxSem <- struct{}{}:
				defer func() { <-s.remuxSem }()
			default:
				w.Header().Set("Retry-After", "5")
				writeError(w, http.StatusTooManyRequests, "too many active remux sessions; try again shortly")
				return
			}
		}
		demuxer, ok := media.DemuxerForExt(filepath.Ext(full))
		if !ok {
			writeError(w, http.StatusBadRequest, "unsupported video container for remux")
			return
		}
		streamCtx, releaseWatch := s.beginDirectWatchStream(w, r, user, string(scope), claims.Path, "")
		defer releaseWatch()
		remuxCtx, cancel := context.WithCancel(streamCtx)
		defer cancel()
		cmd := exec.CommandContext(remuxCtx, "ffmpeg", castRemuxArgs(demuxer, full, claims)...)
		procutil.Configure(cmd)
		cmd.Stderr = io.Discard
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not start cast remux stream")
			return
		}
		if err := cmd.Start(); err != nil {
			writeError(w, http.StatusInternalServerError, "could not launch ffmpeg remux")
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		defer s.endStreamOnMaintenance(w)()
		defer s.endCastStreamOnRevoke(remuxCtx, cancel, w, r, claims)()
		w.WriteHeader(http.StatusOK)
		if _, copyErr := io.Copy(w, stdout); copyErr != nil {
			cancel()
		}
		_ = cmd.Wait()
		return
	}

	f, err := os.Open(full)
	if err != nil {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}
	defer f.Close()
	if ct := player.VideoContentType(filepath.Ext(fi.Name())); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	streamCtx, releaseWatch := s.beginDirectWatchStream(w, r, user, string(scope), claims.Path, "")
	defer releaseWatch()
	liveCtx, endLive := context.WithCancel(streamCtx)
	defer s.endStreamOnMaintenance(w)()
	defer s.endCastStreamOnRevoke(liveCtx, endLive, w, r, claims)()
	http.ServeContent(w, r, fi.Name(), fi.ModTime(), &ctxReadSeeker{ctx: liveCtx, rs: f})
}

func castRemuxArgs(demuxer, full string, claims castTokenClaims) []string {
	args := []string{"-hide_banner", "-loglevel", "error", "-protocol_whitelist", "file"}
	if claims.SeekS > 0 {
		args = append(args, "-ss", strconv.FormatFloat(claims.SeekS, 'f', 3, 64))
	}
	audio := "0:a:0?"
	if claims.Audio > 0 {
		audio = "0:" + strconv.Itoa(claims.Audio) + "?"
	}
	return append(args,
		"-f", demuxer,
		"-i", "file:"+full,
		"-map", "0:v:0", "-map", audio,
		"-c:v", "copy",
		"-c:a", "aac", "-b:a", "192k", "-ac", "2",
		"-movflags", "frag_keyframe+empty_moov+default_base_moof",
		"-f", "mp4", "pipe:1",
	)
}

func (s *Server) handleCastSubtitle(w http.ResponseWriter, r *http.Request) {
	writeCastCORSHeaders(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	claims, err := s.verifyCastToken(r.Context(), r.URL.Query().Get("ct"))
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	if strings.TrimSpace(claims.Subtitle) == "" {
		writeError(w, http.StatusNotFound, "no subtitle attached to cast token")
		return
	}
	user, err := s.resolveCastUser(r.Context(), r, claims)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return
	}
	mediaDir, scope, status, rerr := s.progressRoot(r, claims.RootID, normalizeRelPath(claims.Path))
	if rerr != nil {
		writeError(w, status, rerr.Error())
		return
	}
	if s.subtitleSem != nil {
		select {
		case s.subtitleSem <- struct{}{}:
			defer func() { <-s.subtitleSem }()
		default:
			w.Header().Set("Retry-After", "3")
			writeError(w, http.StatusTooManyRequests, "subtitle processor busy")
			return
		}
	}

	if strings.HasPrefix(claims.Subtitle, "embedded:") {
		idx, perr := strconv.Atoi(strings.TrimPrefix(claims.Subtitle, "embedded:"))
		if perr != nil || idx < 0 || idx > 128 {
			writeError(w, http.StatusBadRequest, "invalid embedded subtitle index")
			return
		}
		if !player.IsVideoExt(filepath.Ext(claims.Path)) || player.IsWorkFile(filepath.Base(normalizeRelPath(claims.Path))) {
			writeError(w, http.StatusBadRequest, "invalid cast media path")
			return
		}
		if !s.kidCanAccessFileIn(r.Context(), user, scope, claims.Path) {
			writeError(w, http.StatusForbidden, "this media file is not on your allowlist")
			return
		}
		full, err := player.SafeResolve(mediaDir, claims.Path)
		if err != nil {
			slog.Warn("cast embedded subtitle media path rejected", "err", err)
			writeError(w, http.StatusForbidden, "media path not allowed")
			return
		}
		vtt, err := media.ExtractEmbeddedSubtitleVTT(r.Context(), full, normalizeRelPath(claims.Path), idx, claims.OffsetMs)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
		_, _ = w.Write(vtt)
		return
	}

	subExt := strings.ToLower(filepath.Ext(claims.Subtitle))
	if subExt != ".vtt" && subExt != ".srt" {
		writeError(w, http.StatusBadRequest, "unsupported subtitle format")
		return
	}
	if !s.kidCanAccessSubtitleSiblingIn(r.Context(), user, scope, mediaDir, claims.Subtitle) {
		writeError(w, http.StatusForbidden, "this subtitle is not on your allowlist")
		return
	}
	fullSub, err := player.SafeResolve(mediaDir, claims.Subtitle)
	if err != nil {
		slog.Warn("cast subtitle path rejected", "err", err)
		writeError(w, http.StatusForbidden, "subtitle path not allowed")
		return
	}
	const maxSubtitleFileBytes = 10 << 20
	sf, err := os.Open(fullSub)
	if err != nil {
		writeError(w, http.StatusNotFound, "subtitle not found")
		return
	}
	defer sf.Close()
	fi, err := sf.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxSubtitleFileBytes {
		writeError(w, http.StatusNotFound, "subtitle not found")
		return
	}
	rawSub, err := io.ReadAll(io.LimitReader(sf, maxSubtitleFileBytes+1))
	if err != nil || int64(len(rawSub)) > maxSubtitleFileBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "subtitle file exceeds 10 MiB limit")
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	_, _ = w.Write([]byte(player.RenderVTT(player.DecodeSubtitleText(rawSub), claims.OffsetMs)))
}

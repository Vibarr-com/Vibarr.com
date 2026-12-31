package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/connect"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/procutil"
)

type watchDeviceContextKey struct{}

func watchDeviceFromContext(ctx context.Context) (*connect.AuthenticatedDevice, bool) {
	d, ok := ctx.Value(watchDeviceContextKey{}).(*connect.AuthenticatedDevice)
	return d, ok
}

func extractDeviceToken(r *http.Request) string {
	if tok := strings.TrimSpace(r.Header.Get("X-Vibarr-Device-Token")); tok != "" {
		return tok
	}
	authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authHdr) > 7 && strings.EqualFold(authHdr[:7], "Bearer ") {
		tok := strings.TrimSpace(authHdr[7:])
		if strings.HasPrefix(tok, connect.DeviceTokenPrefix) {
			return tok
		}
	}
	return ""
}

func (s *Server) handleWatchDevice(pattern string, fn http.HandlerFunc) {
	s.handleWatchDeviceKind(pattern, "", false, fn)
}

func (s *Server) handleWatchDevicePolicyExempt(pattern string, fn http.HandlerFunc) {
	s.handleWatchDeviceKind(pattern, "", true, fn)
}

// handleWatchDeviceKind registers a device-token route. When signedKind is set the route also
// accepts a signed playback link minted for that kind (stream, remux or subtitle).
func (s *Server) handleWatchDeviceKind(pattern, signedKind string, policyExempt bool, fn http.HandlerFunc) {
	s.routes = append(s.routes, RouteSpec{Pattern: pattern, Access: AccessDevice})
	wrapped := withBodyCap(pattern, func(w http.ResponseWriter, r *http.Request) {
		tok := extractDeviceToken(r)
		if tok == "" {
			if st := r.URL.Query().Get(watchSignedParam); signedKind != "" && st != "" {
				authed, code, err := s.authenticateSignedWatch(r, signedKind, st)
				if err != nil {
					writeErrorCode(w, http.StatusUnauthorized, code, err.Error())
					return
				}
				if !policyExempt {
					if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), authed.User); blocked {
						writeErrorCode(w, pStatus, pCode, pDetail)
						return
					}
				}
				ctx := context.WithValue(r.Context(), watchDeviceContextKey{}, authed)
				ctx = context.WithValue(ctx, watchSignedContextKey{}, true)
				fn(w, r.WithContext(ctx))
				return
			}
			writeErrorCode(w, http.StatusUnauthorized, errCodeDeviceTokenRequired, "watch device token required")
			return
		}
		ip := ""
		if s.hosting != nil {
			ip = s.hosting.clientIP(r).String()
		}
		appVer := r.Header.Get("X-Vibarr-App-Version")
		authed, err := s.connect.AuthenticateDevice(r.Context(), tok, ip, appVer)
		if err != nil {
			if errors.Is(err, connect.ErrDeviceUnauthorized) {
				writeErrorCode(w, http.StatusUnauthorized, errCodeDeviceUnauthorized, err.Error())
				return
			}
			logInternalWatchError("device auth", err)
			writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "device authentication error")
			return
		}
		if !policyExempt {
			if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), authed.User); blocked {
				writeErrorCode(w, pStatus, pCode, pDetail)
				return
			}
		}
		ctx := context.WithValue(r.Context(), watchDeviceContextKey{}, authed)
		fn(w, r.WithContext(ctx))
	})
	s.mux.HandleFunc(pattern, wrapped)
}

func logInternalWatchError(op string, err error) {
	slog.Warn("watch api request failed", "op", op, "err", err)
}

// publishDeviceEvent records a pairing or revocation in the owner's activity history.
func (s *Server) publishDeviceEvent(ctx context.Context, eventType string, dev connect.Device, extra map[string]any) {
	if s.events == nil {
		return
	}
	data := map[string]any{
		"device_id":   dev.ID,
		"device_name": dev.DeviceName,
		"platform":    dev.Platform,
		"user_id":     dev.UserID,
	}
	for k, v := range extra {
		data[k] = v
	}
	_, _ = s.events.Publish(context.WithoutCancel(ctx), eventType, data, "watch_device", strconv.FormatInt(dev.ID, 10))
}

func (s *Server) registerConnectRoutes() {
	// Browser-authenticated device management (owners and members; child accounts cannot self-pair).
	s.handleAuth("GET /api/v1/connect/devices", s.handleConnectListDevices)
	s.handleAuth("POST /api/v1/connect/qr", s.handleConnectCreateQR)
	s.handleAuth("POST /api/v1/connect/quick-code/approve", s.handleConnectApproveQuickCode)
	s.handleAuth("DELETE /api/v1/connect/devices/{id}", s.handleConnectRevokeDevice)

	// Decentralized Apple/companion app discovery & pairing (rate-limited).
	s.handlePublic("GET /api/v1/connect/v1/discover", s.handleConnectDiscover)
	s.handlePublic("POST /api/v1/connect/v1/redeem", s.handleConnectRedeemQR)
	s.handlePublic("POST /api/v1/connect/v1/quick-code", s.handleConnectStartQuickCode)
	s.handlePublic("POST /api/v1/connect/v1/quick-code/poll", s.handleConnectPollQuickCode)

	// Device self-service: the device token signs itself out or swaps itself for a fresh one.
	s.handleWatchDevicePolicyExempt("POST /api/v1/connect/v1/logout", s.handleConnectV1Logout)
	s.handleWatchDevicePolicyExempt("POST /api/v1/connect/v1/token/rotate", s.handleConnectV1RotateToken)

	// Scoped Watch-Only API v1 for Apple (iOS / iPadOS / tvOS / macOS) and companion watch clients.
	s.handleWatchDevicePolicyExempt("GET /api/v1/watch/v1/info", s.handleWatchV1Info)
	s.handleWatchDevice("GET /api/v1/watch/v1/catalog", s.handleWatchV1Catalog)
	s.handleWatchDevice("GET /api/v1/watch/v1/continue-watching", s.handleWatchV1ContinueWatching)
	s.handleWatchDevicePolicyExempt("PUT /api/v1/watch/v1/progress", s.handleWatchV1PutProgress)
	s.handleWatchDevice("GET /api/v1/watch/v1/play-info", s.handleWatchV1PlayInfo)
	s.handleWatchDevice("POST /api/v1/watch/v1/hls/start", s.handleWatchV1HLSStart)
	s.handleWatchDeviceKind("GET /api/v1/watch/v1/hls/{id}/index.m3u8", watchKindHLS, false, s.handleWatchV1HLSPlaylist)
	s.handleWatchDeviceKind("GET /api/v1/watch/v1/hls/{id}/{segment}", watchKindHLS, false, s.handleWatchV1HLSSegment)
	s.handleWatchDevice("DELETE /api/v1/watch/v1/hls/{id}", s.handleWatchV1HLSStop)
	s.handleWatchDeviceKind("GET /api/v1/watch/v1/stream", watchKindStream, false, s.handleWatchV1Stream)
	s.handleWatchDeviceKind("GET /api/v1/watch/v1/remux", watchKindRemux, false, s.handleWatchV1Remux)
	s.handleWatchDeviceKind("GET /api/v1/watch/v1/subtitle", watchKindSubtitle, false, s.handleWatchV1Subtitle)
	s.handleWatchDevice("POST /api/v1/watch/v1/signed-url", s.handleWatchV1SignedURL)
	s.handleWatchDevice("GET /api/v1/watch/v1/photos/library", s.handlePhotosLibrary)
	s.handleWatchDevice("GET /api/v1/watch/v1/photos/random", s.handlePhotosRandom)
	s.handleWatchDevice("GET /api/v1/watch/v1/photos/file", s.handlePhotosFile)
}

func hasFFmpegBinary() bool {
	_, err := exec.LookPath("ffmpeg")
	return err == nil
}

func displayRoleLabel(role string) string {
	if role == "kid" {
		return "child"
	}
	return role
}

func isAppleDirectPlayExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case "mp4", ".mp4", "m4v", ".m4v", "mov", ".mov":
		return true
	default:
		return false
	}
}

func (s *Server) handleConnectListDevices(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	if user == nil || user.Role == "kid" {
		writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "not available for child accounts")
		return
	}
	ident, err := s.exchange.GetOrCreateIdentity(r.Context())
	if err != nil {
		logInternalWatchError("connect devices", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "connected devices unavailable")
		return
	}
	isOwner := hasOwnerPrivilege(user)
	devices, err := s.connect.ListDevices(r.Context(), user.ID, isOwner)
	if err != nil {
		logInternalWatchError("connect devices", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "connected devices unavailable")
		return
	}
	suggested := ident.PublicURL
	if suggested == "" {
		suggested = s.suggestedExchangeURL(r)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"server_id":     ident.ServerID,
		"server_name":   ident.ServerName,
		"suggested_url": suggested,
		"hls_remux":     hasFFmpegBinary(),
		"devices":       devices,
	})
}

func (s *Server) handleConnectCreateQR(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	if user == nil || user.Role == "kid" || user.AuthMethod == "local_bypass" || user.AuthMethod == "no_auth" || user.AuthMethod == "api_key" || user.AuthMethod == "pin_session" {
		writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "sign in interactively to pair a companion device")
		return
	}
	var body struct {
		ServerURL string `json:"server_url"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	ident, err := s.exchange.GetOrCreateIdentity(r.Context())
	if err != nil {
		logInternalWatchError("connect devices", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "connected devices unavailable")
		return
	}
	targetURL := strings.TrimSpace(body.ServerURL)
	if targetURL == "" {
		targetURL = ident.PublicURL
	}
	if targetURL == "" {
		targetURL = s.suggestedExchangeURL(r)
	}
	qr, err := s.connect.CreateQRPairPass(r.Context(), user.ID, ident.ServerID, ident.ServerName, targetURL)
	if err != nil {
		if errors.Is(err, connect.ErrInvalidServerURL) {
			writeErrorCode(w, http.StatusBadRequest, errCodeServerURLInvalid, err.Error())
			return
		}
		logInternalWatchError("create qr", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not create pairing code")
		return
	}
	writeJSON(w, http.StatusCreated, qr)
}

func (s *Server) handleConnectApproveQuickCode(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	if user == nil || user.Role == "kid" || user.AuthMethod == "local_bypass" || user.AuthMethod == "no_auth" || user.AuthMethod == "api_key" || user.AuthMethod == "pin_session" {
		writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "sign in interactively to approve a TV pairing code")
		return
	}
	ip := ""
	if s.hosting != nil {
		ip = s.hosting.clientIP(r).String()
	}
	if s.connectRL != nil {
		if ok, waitSec := s.connectRL.Acquire(rlKey("approve:", ip), strconv.FormatInt(user.ID, 10)); !ok {
			writeRateLimited(w, waitSec, "too many code approval attempts; try again shortly")
			return
		}
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "invalid JSON payload")
		return
	}
	dev, err := s.connect.ApproveQuickConnect(r.Context(), user.ID, body.Code)
	if err != nil {
		// A mistyped TV code is "not found" for the signed-in approver, never an auth failure.
		switch {
		case errors.Is(err, connect.ErrCodeExpired):
			writeErrorCode(w, http.StatusNotFound, errCodePairCodeExpired, "this TV code has expired; start pairing again on the TV")
			return
		case errors.Is(err, connect.ErrInvalidCode):
			writeErrorCode(w, http.StatusNotFound, errCodePairCodeInvalid, err.Error())
			return
		}
		if writePairingError(w, err) {
			return
		}
		logInternalWatchError("approve quick code", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not approve pairing code")
		return
	}
	s.publishDeviceEvent(r.Context(), "device.paired", dev, map[string]any{"method": "quick_connect", "approved_by": user.Username})
	writeJSON(w, http.StatusOK, dev)
}

func (s *Server) handleConnectRevokeDevice(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	if user == nil || user.Role == "kid" || user.AuthMethod == "local_bypass" || user.AuthMethod == "no_auth" || user.AuthMethod == "api_key" {
		writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "not allowed")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "invalid device id")
		return
	}
	// Read the device first: once revoked it is no longer listed, and history should still name it.
	revoked := connect.Device{ID: id}
	if devs, lerr := s.connect.ListDevices(r.Context(), user.ID, hasOwnerPrivilege(user)); lerr == nil {
		for _, d := range devs {
			if d.ID == id {
				revoked = d
				break
			}
		}
	}
	if err := s.connect.RevokeDevice(r.Context(), id, user.ID, hasOwnerPrivilege(user)); err != nil {
		if errors.Is(err, connect.ErrDeviceNotFound) {
			writeErrorCode(w, http.StatusNotFound, errCodeDeviceNotFound, err.Error())
			return
		}
		if errors.Is(err, connect.ErrForbidden) {
			writeErrorCode(w, http.StatusForbidden, errCodeForbidden, err.Error())
			return
		}
		logInternalWatchError("revoke device", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not sign out device")
		return
	}
	s.publishDeviceEvent(r.Context(), "device.revoked", revoked, map[string]any{"method": "settings", "revoked_by": user.Username})
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

func (s *Server) handleConnectDiscover(w http.ResponseWriter, r *http.Request) {
	ident, err := s.exchange.GetOrCreateIdentity(r.Context())
	if err != nil {
		logInternalWatchError("discover", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "server identity unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"app":              "Vibarr",
		"server_id":        ident.ServerID,
		"server_name":      ident.ServerName,
		"version":          config.Version,
		"protocol_version": 1,
		"capabilities": map[string]bool{
			"qr_pair":       true,
			"quick_connect": true,
			"direct_play":   true,
			"fmp4_remux":    hasFFmpegBinary(),
			"subtitles":     true,
		},
	})
}

func (s *Server) handleConnectRedeemQR(w http.ResponseWriter, r *http.Request) {
	ip := ""
	if s.hosting != nil {
		ip = s.hosting.clientIP(r).String()
	}
	qrRLKey := rlKey("qr:", ip)
	if s.exchangeRL != nil {
		if ok, waitSec := s.exchangeRL.Acquire(qrRLKey, ""); !ok {
			writeRateLimited(w, waitSec, "too many pairing attempts; try again later")
			return
		}
	}
	var body struct {
		Code       string `json:"code"`
		DeviceName string `json:"device_name"`
		Platform   string `json:"platform"`
		AppVersion string `json:"app_version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "invalid JSON payload")
		return
	}
	res, err := s.connect.RedeemQRPairPass(r.Context(), body.Code, body.DeviceName, body.Platform, body.AppVersion, ip)
	if err != nil {
		if writePairingError(w, err) {
			return
		}
		logInternalWatchError("redeem qr", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not complete pairing")
		return
	}
	if s.exchangeRL != nil {
		s.exchangeRL.Forgive(qrRLKey, "")
	}
	s.publishDeviceEvent(r.Context(), "device.paired", res.Device, map[string]any{"method": "qr"})
	ident, _ := s.exchange.GetOrCreateIdentity(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"device_token": res.DeviceToken,
		"device":       res.Device,
		"server_id":    ident.ServerID,
		"server_name":  ident.ServerName,
	})
}

func (s *Server) handleConnectStartQuickCode(w http.ResponseWriter, r *http.Request) {
	ip := ""
	if s.hosting != nil {
		ip = s.hosting.clientIP(r).String()
	}
	if s.connectRL != nil {
		if ok, waitSec := s.connectRL.Acquire(rlKey("qc_start:", ip), ""); !ok {
			writeRateLimited(w, waitSec, "too many quick-connect requests; try again later")
			return
		}
	}
	var body struct {
		DeviceName string `json:"device_name"`
		Platform   string `json:"platform"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	started, err := s.connect.StartQuickConnect(r.Context(), body.DeviceName, body.Platform)
	if err != nil {
		if errors.Is(err, connect.ErrTooManyPending) {
			writeRateLimited(w, 60, err.Error())
			return
		}
		logInternalWatchError("start quick code", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not start TV pairing")
		return
	}
	writeJSON(w, http.StatusCreated, started)
}

func (s *Server) handleConnectPollQuickCode(w http.ResponseWriter, r *http.Request) {
	ip := ""
	if s.hosting != nil {
		ip = s.hosting.clientIP(r).String()
	}
	// Unknown poll secrets count as failures per address (IPv6 grouped by /64); a valid secret is
	// only paced by its own bucket so polling for the whole pairing window never trips the limit.
	badKey := rlKey("qc_poll_bad:", ip)
	if s.connectRL != nil {
		if ok, waitSec := s.connectRL.Allow(badKey, ""); !ok {
			writeRateLimited(w, waitSec, "too many invalid pairing polls; try again later")
			return
		}
	}
	if ok, waitSec := s.pollIPRL.Allow(normalizeRLIP(ip)); !ok {
		writeRateLimited(w, waitSec, "too many pairing poll requests; slow down")
		return
	}
	var body struct {
		PollSecret string `json:"poll_secret"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "invalid JSON payload")
		return
	}
	secretSum := sha256.Sum256([]byte(strings.TrimSpace(body.PollSecret)))
	if ok, waitSec := s.pollRL.Allow(hex.EncodeToString(secretSum[:16])); !ok {
		writeRateLimited(w, waitSec, "polling too fast; wait the suggested interval")
		return
	}
	res, err := s.connect.PollQuickConnect(r.Context(), body.PollSecret, ip)
	if err != nil {
		if errors.Is(err, connect.ErrInvalidCode) && !errors.Is(err, connect.ErrCodeExpired) && s.connectRL != nil {
			s.connectRL.RecordFailure(badKey, "")
		}
		if writePairingError(w, err) {
			return
		}
		logInternalWatchError("poll quick code", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not check pairing status")
		return
	}
	ident, _ := s.exchange.GetOrCreateIdentity(r.Context())
	out := map[string]any{
		"status":      res.Status,
		"server_id":   ident.ServerID,
		"server_name": ident.ServerName,
		"interval":    connect.QuickPollIntervalSeconds,
	}
	if res.Status == "approved" {
		out["device_token"] = res.DeviceToken
		out["device"] = res.Device
	}
	writeJSON(w, http.StatusOK, out)
}

// writePairingError maps pairing failures to status codes and stable error codes.
func writePairingError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, connect.ErrCodeExpired):
		writeErrorCode(w, http.StatusUnauthorized, errCodePairCodeExpired, "pairing code has expired; start pairing again")
	case errors.Is(err, connect.ErrInvalidCode):
		writeErrorCode(w, http.StatusUnauthorized, errCodePairCodeInvalid, "pairing code is invalid")
	case errors.Is(err, connect.ErrCodeAlreadyClaimed):
		writeErrorCode(w, http.StatusGone, errCodePairCodeClaimed, err.Error())
	case errors.Is(err, connect.ErrDeviceLimit):
		writeErrorCode(w, http.StatusConflict, errCodeDeviceLimit, err.Error())
	default:
		return false
	}
	return true
}

func (s *Server) handleConnectV1Logout(w http.ResponseWriter, r *http.Request) {
	authed, _ := watchDeviceFromContext(r.Context())
	if err := s.connect.RevokeDevice(r.Context(), authed.Device.ID, authed.User.ID, false); err != nil {
		if errors.Is(err, connect.ErrDeviceNotFound) || errors.Is(err, connect.ErrForbidden) {
			writeErrorCode(w, http.StatusUnauthorized, errCodeDeviceUnauthorized, connect.ErrDeviceUnauthorized.Error())
			return
		}
		logInternalWatchError("device logout", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not sign out")
		return
	}
	s.publishDeviceEvent(r.Context(), "device.revoked", authed.Device, map[string]any{"method": "device"})
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

func (s *Server) handleConnectV1RotateToken(w http.ResponseWriter, r *http.Request) {
	authed, _ := watchDeviceFromContext(r.Context())
	res, err := s.connect.RotateDeviceToken(r.Context(), authed.Device.ID, authed.User.ID)
	if err != nil {
		if errors.Is(err, connect.ErrDeviceUnauthorized) {
			writeErrorCode(w, http.StatusUnauthorized, errCodeDeviceUnauthorized, err.Error())
			return
		}
		logInternalWatchError("device token rotate", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not rotate device token")
		return
	}
	s.publishDeviceEvent(r.Context(), "device.token_rotated", res.Device, nil)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"device_token": res.DeviceToken,
		"device":       res.Device,
	})
}

// ── Watch API v1 (/api/v1/watch/v1/*) ───────────────────────────────────────────────

func (s *Server) handleWatchV1Info(w http.ResponseWriter, r *http.Request) {
	authed, _ := watchDeviceFromContext(r.Context())
	ident, _ := s.exchange.GetOrCreateIdentity(r.Context())

	type watchSource struct {
		ID         string `json:"id"`
		PeerID     int64  `json:"peer_id,omitempty"`
		Name       string `json:"name"`
		Local      bool   `json:"local"`
		Status     string `json:"status"`
		MoviesHint int    `json:"movies_count,omitempty"`
		TVHint     int    `json:"tv_count,omitempty"`
	}
	sources := []watchSource{{
		ID:     "local",
		Name:   ident.ServerName,
		Local:  true,
		Status: "online",
	}}
	if authed.User.Role == "owner" && !s.cfg.Features.DisableExchange {
		if peers, err := s.exchange.ListPeers(r.Context()); err == nil {
			for _, p := range peers {
				if !p.CanWatchRemote {
					continue
				}
				sources = append(sources, watchSource{
					ID:         fmt.Sprintf("peer:%d", p.ID),
					PeerID:     p.ID,
					Name:       p.Name,
					Local:      false,
					Status:     p.LastStatus,
					MoviesHint: p.RemoteMoviesCount,
					TVHint:     p.RemoteTVCount,
				})
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"server_id":   ident.ServerID,
		"server_name": ident.ServerName,
		"version":     config.Version,
		"user": map[string]any{
			"username":        authed.User.Username,
			"role":            displayRoleLabel(authed.User.Role),
			"is_owner":        authed.User.Role == "owner",
			"max_rating":      authed.User.MaxRating,
			"can_download":    authed.User.Role == "owner" || authed.User.CanDownload,
			"can_view_photos": authed.User.Role == "owner" || authed.User.CanViewPhotos,
		},
		"device": authed.Device,
		"capabilities": map[string]bool{
			"direct_play":   true,
			"fmp4_remux":    hasFFmpegBinary(),
			"hls_transcode": hasFFmpegBinary(),
			"play_info":     true,
			"subtitles":     true,
			"photos":        true,
			"peers":         authed.User.Role == "owner" && !s.cfg.Features.DisableExchange,
		},
		"sources": sources,
	})
}

type watchV1Subtitle struct {
	Index int    `json:"index"`
	Label string `json:"label"`
	Ext   string `json:"ext"`
	URL   string `json:"url"`
}

type watchV1Item struct {
	ItemID          string            `json:"item_id"`
	RootID          string            `json:"root_id,omitempty"`
	ProgressKey     string            `json:"progress_key"`
	SourceID        string            `json:"source_id"`
	SourceName      string            `json:"source_name"`
	PeerID          int64             `json:"peer_id,omitempty"`
	Name            string            `json:"name"`
	MediaType       string            `json:"media_type"`
	Title           string            `json:"title"`
	Year            int               `json:"year,omitempty"`
	PosterURL       string            `json:"poster_url,omitempty"`
	Overview        string            `json:"overview,omitempty"`
	Season          int               `json:"season,omitempty"`
	Episode         int               `json:"episode,omitempty"`
	EpisodeName     string            `json:"episode_name,omitempty"`
	SizeBytes       int64             `json:"size_bytes"`
	Ext             string            `json:"ext"`
	AppleDirectPlay bool              `json:"apple_direct_play"`
	StreamURL       string            `json:"stream_url"`
	RemuxURL        string            `json:"remux_url,omitempty"`
	Subtitles       []watchV1Subtitle `json:"subtitles"`
	PositionS       float64           `json:"position_s,omitempty"`
	DurationS       float64           `json:"duration_s,omitempty"`
	Completed       bool              `json:"completed,omitempty"`
}

type localWatchTarget struct {
	RootDir string
	RootID  string
	Scope   library.RootID
	RelPath string
}

const maxWatchIDIndexEntries = 50000

func (s *Server) indexWatchTarget(itemID string, t localWatchTarget) {
	if itemID == "" || t.RelPath == "" {
		return
	}
	s.watchIDMu.Lock()
	if s.watchIDIndex == nil {
		s.watchIDIndex = make(map[string]localWatchTarget, 256)
	}
	if len(s.watchIDIndex) >= maxWatchIDIndexEntries {
		clear(s.watchIDIndex)
	}
	s.watchIDIndex[itemID] = t
	s.watchIDMu.Unlock()
}

func (s *Server) lookupIndexedWatchTarget(itemID string) (localWatchTarget, bool) {
	s.watchIDMu.RLock()
	t, ok := s.watchIDIndex[itemID]
	s.watchIDMu.RUnlock()
	return t, ok
}

// resolveLocalWatchV1Target resolves an opaque item ID across all configured roots without
// being bounded by the 500-item catalog scan cap. It checks the O(1) indexed cache first,
// then cataloged paths (closing the ReadMain cursor before any secondary operation), and falls
// back to a context-aware uncapped library walk when a file on disk has not been indexed yet.
func (s *Server) resolveLocalWatchV1Target(ctx context.Context, r *http.Request, user *auth.User, itemID string) (localWatchTarget, []localWatchTarget, bool, error) {
	mainDir := s.configuredMediaDir(r)
	if strings.TrimSpace(mainDir) == "" {
		return localWatchTarget{}, nil, false, nil
	}
	hashItemID, err := s.exchange.NewItemIDHasher(ctx)
	if err != nil {
		return localWatchTarget{}, nil, false, err
	}
	isRestrictedChild := user == nil || (user.Role != "owner" && user.Role != "member")
	type rootEntry struct {
		dir         string
		rootID      string
		scope       library.RootID
		isSecondary bool
	}
	mainRootID := ""
	rootByID := map[string]rootEntry{}
	if s.library != nil {
		if list, lerr := s.library.ListRoots(ctx); lerr == nil {
			for _, lr := range list {
				if lr.IsMain {
					mainRootID = string(lr.ID)
					continue
				}
				re := rootEntry{
					dir:         lr.Path,
					rootID:      string(lr.ID),
					scope:       lr.ID,
					isSecondary: true,
				}
				rootByID[re.rootID] = re
			}
		}
	}
	mainEntry := rootEntry{dir: mainDir, rootID: mainRootID}
	rootByID[""] = mainEntry
	if mainRootID != "" {
		rootByID[mainRootID] = mainEntry
	}

	hashFor := func(re rootEntry, rel string) string {
		if re.isSecondary {
			return hashItemID(re.rootID + "\x00" + rel)
		}
		return hashItemID(rel)
	}
	buildResult := func(re rootEntry, mf player.MediaFile) (localWatchTarget, []localWatchTarget, bool) {
		// Enforce the shared sample/extra eligibility policy (Creators/... always allowed) without
		// issuing extra catalog enrichment queries on every stream/subtitle request.
		if isPlayerSamplePath(mf.RelPath) {
			return localWatchTarget{}, nil, false
		}
		if isRestrictedChild && !s.kidCanAccessFileIn(ctx, user, re.scope, mf.RelPath) {
			return localWatchTarget{}, nil, false
		}
		// Sidecar subtitles matched by player.SidecarSubtitles belong to this already-authorized video.
		allowedSubs := make([]localWatchTarget, 0, len(mf.Subtitles))
		for _, sp := range mf.Subtitles {
			allowedSubs = append(allowedSubs, localWatchTarget{
				RootDir: re.dir,
				RootID:  re.rootID,
				Scope:   re.scope,
				RelPath: sp,
			})
		}
		tgt := localWatchTarget{
			RootDir: re.dir,
			RootID:  re.rootID,
			Scope:   re.scope,
			RelPath: mf.RelPath,
		}
		s.indexWatchTarget(itemID, tgt)
		return tgt, allowedSubs, true
	}

	// O(1) warm in-memory fast path: avoids SQL and filesystem walks on repeated range requests.
	if cached, ok := s.lookupIndexedWatchTarget(itemID); ok {
		if re, exists := rootByID[strings.TrimSpace(cached.RootID)]; exists && hashFor(re, cached.RelPath) == itemID {
			if full, serr := player.SafeResolve(re.dir, cached.RelPath); serr == nil {
				if fi, serr := os.Stat(full); serr == nil && fi.Mode().IsRegular() {
					if target, subs, matched := buildResult(re, player.MediaFile{
						Name:      filepath.Base(full),
						RelPath:   cached.RelPath,
						SizeBytes: fi.Size(),
						Ext:       strings.TrimPrefix(strings.ToLower(filepath.Ext(full)), "."),
						Subtitles: player.SidecarSubtitles(re.dir, cached.RelPath),
					}); matched {
						return target, subs, true, nil
					}
					return localWatchTarget{}, nil, false, nil
				}
			}
		}
	}

	// O(1) durable PRIMARY KEY lookup in watch_media_index: resolves cold lookups after restart
	// or cache eviction directly via the B-tree index with zero table scans or directory walks.
	if persistedRootID, persistedRel, ok := s.lookupPersistedWatchTarget(ctx, itemID); ok {
		if re, exists := rootByID[persistedRootID]; exists && hashFor(re, persistedRel) == itemID {
			if full, serr := player.SafeResolve(re.dir, persistedRel); serr == nil {
				if fi, serr := os.Stat(full); serr == nil && fi.Mode().IsRegular() {
					if target, subs, matched := buildResult(re, player.MediaFile{
						Name:      filepath.Base(full),
						RelPath:   persistedRel,
						SizeBytes: fi.Size(),
						Ext:       strings.TrimPrefix(strings.ToLower(filepath.Ext(full)), "."),
						Subtitles: player.SidecarSubtitles(re.dir, persistedRel),
					}); matched {
						return target, subs, true, nil
					}
					return localWatchTarget{}, nil, false, nil
				}
			}
		}
	}

	// Bounded O(1) negative-miss shortcut checked AFTER positive O(1) lookups so existing items
	// can never be masked, while repeated unknown opaque IDs stop immediately.
	if s.isWatchMissCached(itemID) {
		return localWatchTarget{}, nil, false, nil
	}

	// Never execute uncapped multi-table SQL scans or per-request filesystem walks for unknown or
	// pre-index playback IDs. If watch_media_index has not yet been built, coalesce onto at most
	// one bounded background build, wait briefly for small libraries to populate, then re-check
	// the O(1) PRIMARY KEY index once before recording a bounded negative miss.
	if !s.isWatchIndexPopulated(ctx) {
		doneCh, _ := s.triggerWatchIndexRefresh(mainDir, false)
		if waitWatchRefreshGrace(ctx, doneCh, watchPreIndexLookupGraceWindow) {
			if persistedRootID, persistedRel, ok := s.lookupPersistedWatchTarget(ctx, itemID); ok {
				if re, exists := rootByID[persistedRootID]; exists && hashFor(re, persistedRel) == itemID {
					if full, serr := player.SafeResolve(re.dir, persistedRel); serr == nil {
						if fi, serr := os.Stat(full); serr == nil && fi.Mode().IsRegular() {
							if target, subs, matched := buildResult(re, player.MediaFile{
								Name:      filepath.Base(full),
								RelPath:   persistedRel,
								SizeBytes: fi.Size(),
								Ext:       strings.TrimPrefix(strings.ToLower(filepath.Ext(full)), "."),
								Subtitles: player.SidecarSubtitles(re.dir, persistedRel),
							}); matched {
								return target, subs, true, nil
							}
							return localWatchTarget{}, nil, false, nil
						}
					}
				}
			}
		}
		s.recordWatchMiss(itemID)
		return localWatchTarget{}, nil, false, nil
	}

	// Index is already populated: record bounded miss and allow at most one 60s-debounced refresh.
	s.recordWatchMiss(itemID)
	_, _ = s.triggerWatchIndexRefresh(mainDir, false)
	return localWatchTarget{}, nil, false, nil
}

func (s *Server) handleWatchV1Catalog(w http.ResponseWriter, r *http.Request) {
	authed, _ := watchDeviceFromContext(r.Context())
	ident, _ := s.exchange.GetOrCreateIdentity(r.Context())

	q := r.URL.Query()
	offset := 0
	if raw := strings.TrimSpace(q.Get("offset")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			offset = v
		}
	}
	limit := 500
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			limit = v
			if limit > 1000 {
				limit = 1000
			}
		}
	}
	cursorRaw := strings.TrimSpace(q.Get("cursor"))
	forceRefresh := q.Get("refresh") == "1" && authed.User.Role == "owner"
	includePeers := q.Get("include_peers") != "0" && !s.cfg.Features.DisableExchange

	peerTotal := 0
	if authed.User.Role == "owner" && includePeers {
		s.ensurePeerWatchIndexFresh(r.Context(), forceRefresh)
		if pt, perr := s.readWatchIndexCount(r.Context(), "peers"); perr == nil {
			peerTotal = pt
		}
	}

	// Cursor continuation into peer catalog pages ("peer:..." or "peer:<cursor>") using the
	// persisted indexed watch_peer_index table (O(log N + page), zero catalog reconstruction).
	if strings.HasPrefix(cursorRaw, "peer:") {
		localTotal, _ := s.readWatchIndexCount(r.Context(), "all")
		items := []watchV1Item{}
		hasMore := false
		nextCursor := ""
		if authed.User.Role == "owner" && includePeers {
			var perr error
			items, peerTotal, nextCursor, hasMore, perr = s.queryPeerWatchV1Page(r.Context(), 0, limit, cursorRaw)
			if perr != nil {
				logInternalWatchError("catalog peers", perr)
				writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "catalog unavailable")
				return
			}
		}
		resp := map[string]any{
			"server_name": ident.ServerName,
			"items":       items,
			"total":       localTotal + peerTotal,
			"local_total": localTotal,
			"peer_total":  peerTotal,
			"offset":      offset,
			"limit":       limit,
			"has_more":    hasMore,
		}
		if nextCursor != "" {
			resp["next_cursor"] = nextCursor
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}

	items, localTotal, nextCursor, hasMoreLocal, err := s.queryLocalWatchV1Page(r.Context(), r, authed.User, ident.ServerName, offset, limit, cursorRaw, forceRefresh)
	if err != nil {
		logInternalWatchError("catalog", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "catalog unavailable")
		return
	}

	total := localTotal + peerTotal
	hasMore := hasMoreLocal
	if authed.User.Role == "owner" && includePeers && !hasMoreLocal && peerTotal > 0 {
		peerOffset := 0
		if cursorRaw == "" && offset > localTotal {
			peerOffset = offset - localTotal
		}
		need := limit - len(items)
		if need > 0 {
			peerItems, pt, pNext, pMore, perr := s.queryPeerWatchV1Page(r.Context(), peerOffset, need, "")
			if perr != nil {
				logInternalWatchError("catalog peers", perr)
				writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "catalog unavailable")
				return
			}
			peerTotal = pt
			total = localTotal + peerTotal
			items = append(items, peerItems...)
			if pMore {
				hasMore = true
				nextCursor = pNext
			}
		} else if peerOffset < peerTotal {
			// Local page filled limit exactly and remote peer items follow; emit "peer:" to start
			// peer cursor traversal cleanly on the next hop.
			hasMore = true
			nextCursor = "peer:"
		}
	}

	resp := map[string]any{
		"server_name": ident.ServerName,
		"items":       items,
		"total":       total,
		"local_total": localTotal,
		"peer_total":  peerTotal,
		"offset":      offset,
		"limit":       limit,
		"has_more":    hasMore,
	}
	if nextCursor != "" {
		resp["next_cursor"] = nextCursor
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleWatchV1ContinueWatching(w http.ResponseWriter, r *http.Request) {
	authed, _ := watchDeviceFromContext(r.Context())
	items, err := s.continueWatchingForUser(r.Context(), authed.User)
	if err != nil {
		logInternalWatchError("continue watching", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "continue watching unavailable")
		return
	}
	if hashItemID, herr := s.exchange.NewItemIDHasher(r.Context()); herr == nil {
		mainDir := s.configuredMediaDir(r)
		mainRootID, rootDirs, _ := s.loadWatchRoots(r.Context(), mainDir)
		for i := range items {
			if _, isPeer := isPeerProgressKey(items[i].RelPath); isPeer {
				continue
			}
			hashInput := items[i].RelPath
			if items[i].RootID != "" && items[i].RootID != mainRootID {
				hashInput = items[i].RootID + "\x00" + items[i].RelPath
			}
			id := hashItemID(hashInput)
			items[i].ItemID = id
			items[i].StreamURL = fmt.Sprintf("/api/v1/watch/v1/stream?item=%s", id)
			// Persist the issued opaque ID mapping only for verified, eligible on-disk videos
			// so subsequent playback hits watch_media_index in O(1) without polluting the index.
			ext := strings.ToLower(filepath.Ext(items[i].RelPath))
			if !isPlayerSamplePath(items[i].RelPath) && player.IsVideoExt(ext) {
				if _, _, ok := s.lookupPersistedWatchTarget(r.Context(), id); !ok {
					rdir := mainDir
					rootOK := true
					if items[i].RootID != "" && items[i].RootID != mainRootID {
						if rd, exists := rootDirs[items[i].RootID]; exists && rd != "" {
							rdir = rd
						} else {
							rootOK = false
						}
					}
					if rootOK {
						if full, serr := player.SafeResolve(rdir, items[i].RelPath); serr == nil {
							if fi, serr := os.Stat(full); serr == nil && fi.Mode().IsRegular() {
								s.upsertPersistedWatchTarget(r.Context(), id, items[i].RootID, player.MediaFile{
									Name:      filepath.Base(items[i].RelPath),
									RelPath:   items[i].RelPath,
									Title:     items[i].Title,
									MediaType: items[i].MediaType,
									SizeBytes: fi.Size(),
									Ext:       strings.TrimPrefix(ext, "."),
								})
							}
						}
					}
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleWatchV1PutProgress(w http.ResponseWriter, r *http.Request) {
	authed, _ := watchDeviceFromContext(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		ProgressKey string          `json:"progress_key"`
		Path        string          `json:"path"`
		RootID      string          `json:"root_id"`
		PositionS   float64         `json:"position_s"`
		DurationS   float64         `json:"duration_s"`
		PlayMode    string          `json:"play_mode"`
		ClientName  string          `json:"client_name"`
		Paused      bool            `json:"paused"`
		ClientTS    json.RawMessage `json:"client_ts"`
		UpdatedAt   json.RawMessage `json:"updated_at"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "invalid JSON")
		return
	}
	key := strings.TrimSpace(body.ProgressKey)
	if key == "" {
		key = strings.TrimSpace(body.Path)
	}
	rel := normalizeRelPath(key)
	if rel == "" {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "progress_key is required")
		return
	}
	if math.IsNaN(body.PositionS) || math.IsInf(body.PositionS, 0) ||
		math.IsNaN(body.DurationS) || math.IsInf(body.DurationS, 0) ||
		body.PositionS < 0 || body.DurationS < 0 || body.DurationS > 86400 {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "invalid position_s or duration_s")
		return
	}
	if body.DurationS > 0 && body.PositionS > body.DurationS {
		body.PositionS = body.DurationS
	}
	rawTS := body.ClientTS
	if len(rawTS) == 0 {
		rawTS = body.UpdatedAt
	}
	clientAt, err := parseClientTimestamp(rawTS)
	if err != nil {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "client_ts must be an RFC 3339 time or unix seconds/milliseconds")
		return
	}
	var scopeRootID string
	if peerID, isPeer := isPeerProgressKey(rel); isPeer {
		if authed.User.Role != "owner" {
			writeErrorCode(w, http.StatusForbidden, errCodeOwnerRequired, "Owner permission required")
			return
		}
		if _, err := s.exchange.GetPeer(r.Context(), peerID); err != nil {
			writeErrorCode(w, http.StatusNotFound, errCodePeerUnavailable, "connected server not found")
			return
		}
	} else {
		if isPlayerSamplePath(rel) {
			writeErrorCode(w, http.StatusNotFound, errCodeItemNotFound, "media file not found")
			return
		}
		dir, scope, status, perr := s.progressRoot(r, body.RootID, rel)
		if perr != nil {
			code := errCodeItemNotFound
			switch status {
			case http.StatusBadRequest:
				code = errCodeInvalidRequest
			case http.StatusInternalServerError:
				code = errCodeInternal
			}
			writeErrorCode(w, status, code, perr.Error())
			return
		}
		scopeRootID = string(scope)
		if !s.kidCanAccessFileIn(r.Context(), authed.User, scope, rel) {
			writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "not allowed")
			return
		}
		full, err := player.SafeResolve(dir, rel)
		if err != nil {
			logInternalWatchError("progress resolve", err)
			writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "media path not allowed")
			return
		}
		if fi, err := os.Stat(full); err != nil || !fi.Mode().IsRegular() {
			writeErrorCode(w, http.StatusNotFound, errCodeItemNotFound, "media file not found")
			return
		}
	}
	completed := 0
	if body.DurationS > 0 && (body.PositionS >= 0.92*body.DurationS || (body.DurationS > 300 && body.DurationS-body.PositionS <= 120)) {
		completed = 1
	}
	devClient := body.ClientName
	if strings.TrimSpace(devClient) == "" {
		devClient = deviceClientLabel(authed.Device.DeviceName, authed.Device.Platform)
	}
	s.recordWatchProgress(r.Context(), r, authed.User, scopeRootID, rel, body.PositionS, body.DurationS, completed != 0, body.Paused, body.PlayMode, devClient)
	if body.PositionS < shortLookS && completed == 0 {
		if saved, ok := s.savedWatchProgress(r.Context(), authed.User.ID, library.RootID(scopeRootID), rel); ok && saved.Completed {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	// Match browser progress throttling & 500-row retention cap per user.
	tkey := fmt.Sprintf("%d:%s:%s", authed.User.ID, scopeRootID, rel)
	s.progressMu.Lock()
	if completed == 0 {
		// A seek moves the position far, so it is saved even right after another save.
		if last, ok := s.progressThrottle[tkey]; ok && time.Since(last.at) < 5*time.Second && math.Abs(body.PositionS-last.pos) < progressSeekJumpS {
			s.progressMu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	s.progressThrottle[tkey] = progressStamp{at: time.Now(), pos: body.PositionS}
	if len(s.progressThrottle) > 10000 {
		cutoff := time.Now().Add(-5 * time.Minute)
		for k, ts := range s.progressThrottle {
			if ts.at.Before(cutoff) {
				delete(s.progressThrottle, k)
			}
		}
		if len(s.progressThrottle) > 10000 {
			clear(s.progressThrottle)
			s.progressThrottle[tkey] = progressStamp{at: time.Now(), pos: body.PositionS}
		}
	}
	s.progressMu.Unlock()

	stored, err := s.upsertWatchProgressAt(r.Context(), authed.User.ID, library.RootID(scopeRootID), rel, body.PositionS, body.DurationS, completed, clientAt)
	if err != nil {
		// Nothing was stored, so the next report must not be throttled.
		s.progressMu.Lock()
		delete(s.progressThrottle, tkey)
		s.progressMu.Unlock()
		if errors.Is(err, errProgressStale) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"code":   errCodeProgressStale,
				"detail": "a newer position is already saved for this item",
				"progress": map[string]any{
					"progress_key": rel,
					"position_s":   stored.PositionS,
					"duration_s":   stored.DurationS,
					"completed":    stored.Completed,
					"updated_at":   stored.UpdatedAt,
				},
			})
			return
		}
		logInternalWatchError("progress save", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not save progress")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"progress_key": rel,
		"position_s":   body.PositionS,
		"duration_s":   body.DurationS,
		"completed":    completed != 0,
		"updated_at":   stored.UpdatedAt,
	})
}

// parseClientTimestamp reads the time a client observed a playback position. Empty means "now".
func parseClientTimestamp(raw json.RawMessage) (time.Time, error) {
	txt := strings.TrimSpace(string(raw))
	if txt == "" || txt == "null" {
		return time.Time{}, nil
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		str = strings.TrimSpace(str)
		if str == "" {
			return time.Time{}, nil
		}
		return time.Parse(time.RFC3339Nano, str)
	}
	var num float64
	if err := json.Unmarshal(raw, &num); err != nil || num <= 0 || math.IsNaN(num) || math.IsInf(num, 0) {
		return time.Time{}, errors.New("invalid client timestamp")
	}
	if num >= 1e11 {
		return time.UnixMilli(int64(num)), nil
	}
	return time.Unix(int64(num), 0), nil
}

const maxWatchItemIDLen = 128

// endWatchDeviceStreamOnRevoke periodically re-verifies that the paired watch device is still
// active and its user is allowed to play, cancelling the stream on revocation or policy block.
func (s *Server) endWatchDeviceStreamOnRevoke(ctx context.Context, cancel context.CancelFunc, w http.ResponseWriter, deviceID, userID int64) func() {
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
			live, err := s.connect.LookupDevice(ctx, deviceID, userID)
			if err != nil {
				if !errors.Is(err, connect.ErrDeviceUnauthorized) {
					continue
				}
			} else if live != nil {
				if blocked, _, _, _ := s.CheckPlaybackPolicy(ctx, live.User); !blocked {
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

func (s *Server) handleWatchV1Stream(w http.ResponseWriter, r *http.Request) {
	authed, _ := watchDeviceFromContext(r.Context())
	itemID := strings.TrimSpace(r.URL.Query().Get("item"))
	if itemID == "" || len(itemID) > maxWatchItemIDLen {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "item is required")
		return
	}
	if peerStr := strings.TrimSpace(r.URL.Query().Get("peer_id")); peerStr != "" {
		if authed.User.Role != "owner" {
			writeErrorCode(w, http.StatusForbidden, errCodeOwnerRequired, "Owner permission required")
			return
		}
		if s.cfg.Features.DisableExchange {
			writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "Library Exchange is disabled by server configuration")
			return
		}
		peerID, err := strconv.ParseInt(peerStr, 10, 64)
		if err != nil || peerID <= 0 {
			writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "invalid peer_id")
			return
		}
		releaseSlot, ok := s.acquireWatchSession(authed.User, authed.Device.ID, fmt.Sprintf("peer:%d:%s", peerID, itemID))
		if !ok {
			w.Header().Set("Retry-After", "5")
			writeErrorCode(w, http.StatusTooManyRequests, errCodeStreamLimit, "too many concurrent streams")
			return
		}
		defer releaseSlot()
		peerCtx, cancelPeer := context.WithCancel(r.Context())
		defer cancelPeer()
		resp, err := s.exchange.OpenPeerStream(peerCtx, peerID, itemID, r.Header.Get("Range"), r.Header.Get("If-Range"))
		if err != nil {
			writeErrorCode(w, http.StatusBadGateway, errCodePeerUnavailable, "could not stream from connected server")
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
			writeErrorCode(w, http.StatusBadGateway, errCodePeerUnavailable, fmt.Sprintf("peer stream failed (HTTP %d)", resp.StatusCode))
			return
		}
		if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			for _, hdr := range []string{"Content-Range", "Accept-Ranges"} {
				if v := resp.Header.Get(hdr); v != "" {
					w.Header().Set(hdr, v)
				}
			}
			w.Header().Set("Cache-Control", "private")
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		rawCT := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
		safeCT := sanitizePeerVideoContentType(rawCT)
		if safeCT == "" {
			writeErrorCode(w, http.StatusBadGateway, errCodePeerUnavailable, "peer server returned an unsupported media content type")
			return
		}
		w.Header().Set("Content-Type", safeCT)
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Disposition", "inline")
		for _, hdr := range []string{"Content-Length", "Content-Range", "Accept-Ranges", "Last-Modified", "ETag"} {
			if v := resp.Header.Get(hdr); v != "" {
				w.Header().Set(hdr, v)
			}
		}
		w.Header().Set("Cache-Control", "private")
		defer s.endStreamOnMaintenance(w)()
		defer s.endWatchDeviceStreamOnRevoke(peerCtx, cancelPeer, w, authed.Device.ID, authed.User.ID)()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}

	target, _, ok, err := s.resolveLocalWatchV1Target(r.Context(), r, authed.User, itemID)
	if err != nil {
		logInternalWatchError("stream resolve", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not open media item")
		return
	}
	if !ok {
		writeErrorCode(w, http.StatusNotFound, errCodeItemNotFound, "media item not found")
		return
	}
	full, err := player.SafeResolve(target.RootDir, target.RelPath)
	if err != nil {
		logInternalWatchError("stream path", err)
		writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "media path not allowed")
		return
	}
	if s.isDirectStreamStopped(authed.User.ID, string(target.Scope), target.RelPath) {
		writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "playback stream was stopped by the server owner")
		return
	}

	f, err := os.Open(full)
	if err != nil {
		writeErrorCode(w, http.StatusNotFound, errCodeItemNotFound, "media file not found")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeErrorCode(w, http.StatusNotFound, errCodeItemNotFound, "invalid media file")
		return
	}
	releaseSlot, ok := s.acquireWatchSession(authed.User, authed.Device.ID, itemID)
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeErrorCode(w, http.StatusTooManyRequests, errCodeStreamLimit, "too many concurrent streams")
		return
	}
	defer releaseSlot()
	streamCtx, releaseWatch := s.beginDirectWatchStream(w, r, authed.User, string(target.Scope), target.RelPath, deviceClientLabel(authed.Device.DeviceName, authed.Device.Platform))
	defer releaseWatch()
	liveCtx, endLive := context.WithCancel(streamCtx)
	w.Header().Set("Cache-Control", "private")
	if ct := player.VideoContentType(filepath.Ext(info.Name())); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	defer s.endStreamOnMaintenance(w)()
	defer s.endWatchDeviceStreamOnRevoke(liveCtx, endLive, w, authed.Device.ID, authed.User.ID)()
	http.ServeContent(w, r, info.Name(), info.ModTime(), &ctxReadSeeker{ctx: liveCtx, rs: f})
}

// endStreamOnMaintenance ends a media response once exclusive maintenance begins, so an open or
// paused player cannot hold a backup restore back. The returned func stops the watch.
func (s *Server) endStreamOnMaintenance(w http.ResponseWriter) func() {
	stop := s.maint.StreamStopCh()
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-stop:
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now())
		case <-done:
		}
	}()
	return func() {
		close(done)
		<-exited
	}
}

// handleWatchV1Remux remuxes MKV/non-MP4 containers on the fly into fragmented MP4 (video copy + AAC audio)
// using a pinned demuxer and strict file-only protocol whitelist.
func (s *Server) handleWatchV1Remux(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		return
	}
	authed, _ := watchDeviceFromContext(r.Context())
	if !hasFFmpegBinary() {
		writeErrorCode(w, http.StatusNotImplemented, errCodeRemuxUnavailable, "FFmpeg is not installed on this server")
		return
	}
	itemID := strings.TrimSpace(r.URL.Query().Get("item"))
	if itemID == "" || len(itemID) > maxWatchItemIDLen {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "item is required")
		return
	}

	target, _, ok, err := s.resolveLocalWatchV1Target(r.Context(), r, authed.User, itemID)
	if err != nil {
		logInternalWatchError("remux resolve", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not open media item")
		return
	}
	if !ok {
		writeErrorCode(w, http.StatusNotFound, errCodeItemNotFound, "media item not found")
		return
	}
	full, err := player.SafeResolve(target.RootDir, target.RelPath)
	if err != nil {
		logInternalWatchError("remux path", err)
		writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "media path not allowed")
		return
	}
	if s.isDirectStreamStopped(authed.User.ID, string(target.Scope), target.RelPath) {
		writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "playback stream was stopped by the server owner")
		return
	}
	fi, err := os.Stat(full)
	if err != nil || !fi.Mode().IsRegular() {
		writeErrorCode(w, http.StatusNotFound, errCodeItemNotFound, "media file not found")
		return
	}
	demuxer, ok := media.DemuxerForExt(filepath.Ext(full))
	if !ok {
		writeErrorCode(w, http.StatusBadRequest, errCodeUnsupportedContainer, "unsupported video container for remux")
		return
	}

	releaseSlot, ok := s.acquireWatchSession(authed.User, authed.Device.ID, itemID)
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeErrorCode(w, http.StatusTooManyRequests, errCodeStreamLimit, "too many concurrent streams")
		return
	}
	defer releaseSlot()

	if s.remuxSem != nil {
		select {
		case s.remuxSem <- struct{}{}:
			defer func() { <-s.remuxSem }()
		default:
			w.Header().Set("Retry-After", "5")
			writeErrorCode(w, http.StatusTooManyRequests, errCodeRemuxBusy, "too many active remux sessions; try again shortly")
			return
		}
	}

	streamCtx, releaseWatch := s.beginDirectWatchStream(w, r, authed.User, string(target.Scope), target.RelPath, deviceClientLabel(authed.Device.DeviceName, authed.Device.Platform))
	defer releaseWatch()
	remuxCtx, cancel := context.WithCancel(streamCtx)
	defer cancel()
	codec := probeRemuxVideoCodec(remuxCtx, demuxer, full)
	cmd := exec.CommandContext(remuxCtx, "ffmpeg", remuxFFmpegArgs(demuxer, full, codec)...)
	procutil.Configure(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not start remux stream")
		return
	}
	if err := cmd.Start(); err != nil {
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not launch ffmpeg remux")
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	defer s.endStreamOnMaintenance(w)()
	defer s.endWatchDeviceStreamOnRevoke(remuxCtx, cancel, w, authed.Device.ID, authed.User.ID)()
	w.WriteHeader(http.StatusOK)
	if _, copyErr := io.Copy(w, stdout); copyErr != nil {
		cancel()
	}
	_ = cmd.Wait()
}

// remuxFFmpegArgs builds the fragmented-MP4 remux command. HEVC is tagged hvc1, the only HEVC
// sample entry Apple players accept; copying an MKV keeps the hev1 tag otherwise.
func remuxFFmpegArgs(demuxer, full, videoCodec string) []string {
	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "file",
		"-f", demuxer,
		"-i", full,
		"-map", "0:v:0", "-map", "0:a:0?",
		"-c:v", "copy",
	}
	switch strings.ToLower(strings.TrimSpace(videoCodec)) {
	case "hevc", "h265":
		args = append(args, "-tag:v", "hvc1")
	}
	return append(args,
		"-c:a", "aac", "-b:a", "192k", "-ac", "2",
		"-movflags", "frag_keyframe+empty_moov+default_base_moof",
		"-f", "mp4", "pipe:1",
	)
}

// probeRemuxVideoCodec returns the first video stream's codec name, or "" when it cannot be read.
func probeRemuxVideoCodec(ctx context.Context, demuxer, full string) string {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		return ""
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, "ffprobe",
		"-v", "error",
		"-protocol_whitelist", "file",
		"-f", demuxer,
		"-select_streams", "v:0",
		"-show_entries", "stream=codec_name",
		"-of", "default=noprint_wrappers=1:nokey=1",
		full,
	)
	procutil.Configure(cmd)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
}

func (s *Server) handleWatchV1Subtitle(w http.ResponseWriter, r *http.Request) {
	authed, _ := watchDeviceFromContext(r.Context())
	itemID := strings.TrimSpace(r.URL.Query().Get("item"))
	subIdx, err := strconv.Atoi(r.URL.Query().Get("sub"))
	if itemID == "" || len(itemID) > maxWatchItemIDLen || err != nil || subIdx < 0 {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "item and sub are required")
		return
	}
	offsetMs, _ := strconv.ParseInt(r.URL.Query().Get("offset_ms"), 10, 64)
	if s.subtitleSem != nil {
		select {
		case s.subtitleSem <- struct{}{}:
			defer func() { <-s.subtitleSem }()
		default:
			w.Header().Set("Retry-After", "2")
			writeErrorCode(w, http.StatusTooManyRequests, errCodeRateLimited, "too many subtitle requests in progress")
			return
		}
	}
	if peerStr := strings.TrimSpace(r.URL.Query().Get("peer_id")); peerStr != "" {
		if authed.User.Role != "owner" {
			writeErrorCode(w, http.StatusForbidden, errCodeOwnerRequired, "Owner permission required")
			return
		}
		if s.cfg.Features.DisableExchange {
			writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "Library Exchange is disabled by server configuration")
			return
		}
		peerID, err := strconv.ParseInt(peerStr, 10, 64)
		if err != nil || peerID <= 0 {
			writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "invalid peer_id")
			return
		}
		raw, err := s.exchange.FetchPeerSubtitle(r.Context(), peerID, itemID, subIdx, offsetMs)
		if err != nil {
			logInternalWatchError("peer subtitle", err)
			writeErrorCode(w, http.StatusBadGateway, errCodePeerUnavailable, "could not fetch subtitle from connected server")
			return
		}
		sanitized := player.RenderVTT(player.DecodeSubtitleText(raw), 0)
		w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private")
		_, _ = w.Write([]byte(sanitized))
		return
	}
	_, subs, ok, err := s.resolveLocalWatchV1Target(r.Context(), r, authed.User, itemID)
	if err != nil {
		logInternalWatchError("subtitle resolve", err)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not open subtitle")
		return
	}
	if !ok || subIdx >= len(subs) {
		writeErrorCode(w, http.StatusNotFound, errCodeSubtitleNotFound, "subtitle track not found")
		return
	}
	subTarget := subs[subIdx]
	if !s.kidCanAccessFileIn(r.Context(), authed.User, subTarget.Scope, subTarget.RelPath) && !s.kidCanAccessSubtitleSiblingIn(r.Context(), authed.User, subTarget.Scope, subTarget.RootDir, subTarget.RelPath) {
		writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "subtitle not allowed for this profile")
		return
	}
	full, err := player.SafeResolve(subTarget.RootDir, subTarget.RelPath)
	if err != nil {
		logInternalWatchError("subtitle path", err)
		writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "subtitle path not allowed")
		return
	}
	const maxSub = 10 << 20
	sf, err := os.Open(full)
	if err != nil {
		writeErrorCode(w, http.StatusNotFound, errCodeSubtitleNotFound, "subtitle not found")
		return
	}
	defer sf.Close()
	fi, err := sf.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		writeErrorCode(w, http.StatusNotFound, errCodeSubtitleNotFound, "subtitle not found")
		return
	}
	if fi.Size() > maxSub {
		writeErrorCode(w, http.StatusNotFound, errCodeSubtitleNotFound, "subtitle unavailable")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(sf, maxSub+1))
	if err != nil || int64(len(raw)) > maxSub {
		writeErrorCode(w, http.StatusNotFound, errCodeSubtitleNotFound, "subtitle unavailable")
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(player.RenderVTT(player.DecodeSubtitleText(raw), offsetMs)))
}

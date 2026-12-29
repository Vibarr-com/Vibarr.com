package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/player"
)

// ShutdownLiveTranscodes stops every live playback session and removes its temporary files.
func (s *Server) ShutdownLiveTranscodes() {
	if s.liveTranscode != nil {
		s.liveTranscode.Shutdown()
	}
	s.ShutdownOnDemand()
	s.shutdownIssueReplaceJobs()
	s.resetWatchParties()
}

func (s *Server) liveTranscodeSettingsBody(ctx context.Context, policy media.LiveTranscodePolicy) map[string]any {
	return map[string]any{
		"policy":                 policy,
		"gpus":                   media.DetectGPUs(ctx),
		"active_sessions":        s.liveTranscode.ListActiveSessions(),
		"balancer":               s.liveTranscode.Balancer().Snapshot(),
		"ffmpeg_available":       hasFFmpegBinary(),
		"tone_mapping_available": media.FFmpegHasFilter(ctx, "zscale"),
	}
}

func (s *Server) handleGetLiveTranscodeSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.liveTranscodeSettingsBody(r.Context(), media.LoadLiveTranscodePolicy(r.Context(), s.db)))
}

func (s *Server) handlePutLiveTranscodeSettings(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	p := media.LoadLiveTranscodePolicy(r.Context(), s.db)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid playback settings")
		return
	}
	saved, err := media.SaveLiveTranscodePolicy(r.Context(), s.db, p)
	if err != nil {
		if _, verr := p.Validate(); verr != nil {
			writeError(w, http.StatusBadRequest, verr.Error())
			return
		}
		slog.Warn("could not save playback settings", "err", err)
		writeError(w, http.StatusInternalServerError, "could not save playback settings")
		return
	}
	writeJSON(w, http.StatusOK, s.liveTranscodeSettingsBody(r.Context(), saved))
}

type livePlaybackRequest struct {
	Path           string             `json:"path"`
	RootID         string             `json:"root_id"`
	Quality        string             `json:"quality"`
	StartS         float64            `json:"start_s"`
	ForceTranscode bool               `json:"force_transcode"`
	Client         *player.ClientCaps `json:"client"`
}

// liveTarget is a library file a viewer may play, already confined to its library folder.
type liveTarget struct {
	full  string
	rel   string
	scope library.RootID
}

// resolveLiveTarget applies the same checks as direct streaming: playable extension, no work
// files, the library folder, the child allowlist and confinement to the folder.
func (s *Server) resolveLiveTarget(r *http.Request, user *auth.User, rel, rootID string) (liveTarget, int, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") || strings.Contains(rel, "\x00") {
		return liveTarget{}, http.StatusBadRequest, errors.New("media path not allowed")
	}
	for _, seg := range strings.Split(strings.ReplaceAll(rel, "\\", "/"), "/") {
		if seg == ".." {
			return liveTarget{}, http.StatusForbidden, errors.New("media path not allowed")
		}
	}
	if !player.IsVideoExt(filepath.Ext(rel)) {
		return liveTarget{}, http.StatusBadRequest, errors.New("only supported video files can be played")
	}
	if player.IsWorkFile(filepath.Base(normalizeRelPath(rel))) {
		return liveTarget{}, http.StatusNotFound, errors.New("media file not found")
	}
	rootDir, scope, status, err := s.progressRoot(r, rootID, rel)
	if err != nil {
		return liveTarget{}, status, err
	}
	if !s.kidCanAccessFileIn(r.Context(), user, scope, rel) {
		return liveTarget{}, http.StatusForbidden, errors.New("this media file is not on your allowlist")
	}
	full, err := player.SafeResolve(rootDir, rel)
	if err != nil {
		return liveTarget{}, http.StatusForbidden, errors.New("media path not allowed")
	}
	fi, err := os.Stat(full)
	if err != nil || !fi.Mode().IsRegular() {
		return liveTarget{}, http.StatusNotFound, errors.New("media file not found")
	}
	return liveTarget{full: full, rel: normalizeRelPath(rel), scope: scope}, http.StatusOK, nil
}

var (
	liveInspectSlots = make(chan struct{}, 4)
	liveInspectWait  = 15 * time.Second
)

func acquireLiveInspectSlot(ctx context.Context) (func(), bool) {
	timer := time.NewTimer(liveInspectWait)
	defer timer.Stop()
	select {
	case liveInspectSlots <- struct{}{}:
		return func() { <-liveInspectSlots }, true
	case <-ctx.Done():
		return nil, false
	case <-timer.C:
		return nil, false
	}
}

func inspectLiveTarget(ctx context.Context, t liveTarget) (media.InspectResult, int, error) {
	releaseSlot, ok := acquireLiveInspectSlot(ctx)
	if !ok {
		return media.InspectResult{}, http.StatusTooManyRequests, errors.New("media inspection is busy; try again in a moment")
	}
	defer releaseSlot()
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ir, err := media.InspectFile(pctx, t.full, t.rel)
	if err != nil {
		if strings.Contains(err.Error(), "ffprobe not found") {
			return media.InspectResult{}, http.StatusServiceUnavailable, errors.New("ffprobe is not installed on this server")
		}
		return media.InspectResult{}, http.StatusUnprocessableEntity, errors.New("this video could not be read")
	}
	return ir, http.StatusOK, nil
}

func clientCapsFor(r *http.Request, req livePlaybackRequest) player.ClientCaps {
	caps := player.ClientCapsFromUserAgent(r.UserAgent())
	if req.Client != nil {
		caps = *req.Client
	}
	if strings.TrimSpace(req.Quality) != "" {
		caps.QualityPreset = req.Quality
	}
	if caps.MaxBitrateKbps < 0 {
		caps.MaxBitrateKbps = 0
	}
	if caps.MaxBitrateKbps > 200000 {
		caps.MaxBitrateKbps = 200000
	}
	return caps
}

func decodeLiveRequest(w http.ResponseWriter, r *http.Request) (livePlaybackRequest, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	var req livePlaybackRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return req, false
	}
	if math.IsNaN(req.StartS) || math.IsInf(req.StartS, 0) || req.StartS < 0 {
		req.StartS = 0
	}
	return req, true
}

func liveStreamQuery(t liveTarget, extra url.Values) string {
	q := url.Values{}
	q.Set("path", t.rel)
	if t.scope != "" {
		q.Set("root_id", string(t.scope))
	}
	for k, v := range extra {
		q[k] = v
	}
	return q.Encode()
}

func (s *Server) handlePlayInfo(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeLiveRequest(w, r)
	if !ok {
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return
	}
	target, status, err := s.resolveLiveTarget(r, user, req.Path, req.RootID)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	ir, status, err := inspectLiveTarget(r.Context(), target)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	policy := media.LoadLiveTranscodePolicy(r.Context(), s.db)
	caps := clientCapsFor(r, req)
	d := player.DecidePlayback(ir, caps, policy)

	ffmpegOK := hasFFmpegBinary()
	stream := map[string]any{}
	if d.Mode == player.ModeDirectPlay {
		stream["direct_url"] = "/api/v1/player/stream?" + liveStreamQuery(target, nil)
	}
	if policy.Enabled && ffmpegOK && d.Mode != player.ModeUnavailable {
		stream["hls_start_url"] = "/api/v1/player/hls/start"
		stream["fmp4_url"] = "/api/v1/player/transcode?" + liveStreamQuery(target, url.Values{"quality": {d.Quality}})
	}

	video := map[string]any{}
	if len(ir.Video) > 0 {
		v := ir.Video[0]
		video = map[string]any{"codec": v.Codec, "width": v.Width, "height": v.Height, "bit_depth": v.BitDepth, "hdr": v.HDR, "fps": v.FPS}
	}
	audio := make([]map[string]any, 0, len(ir.Audio))
	for _, a := range ir.Audio {
		audio = append(audio, map[string]any{"index": a.Index, "codec": a.Codec, "channels": a.Channels, "language": a.Language, "title": a.Title, "default": a.Default})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":            d.Mode,
		"reason":          d.Reason,
		"decision":        d,
		"stream":          stream,
		"quality_options": player.QualityOptions(ir),
		"client":          caps,
		"live_enabled":    policy.Enabled,
		"media": map[string]any{
			"path":         target.rel,
			"root_id":      string(target.scope),
			"container":    ir.Container,
			"duration_s":   ir.DurationSeconds,
			"size_bytes":   ir.SizeBytes,
			"bitrate_kbps": ir.BitrateBps / 1000,
			"video":        video,
			"audio":        audio,
		},
	})
}

// liveErrorStatus maps a session error to an HTTP status and a message safe to show any viewer.
func liveErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, player.ErrTooManyUserSessions), errors.Is(err, player.ErrTooManySessions), errors.Is(err, media.ErrLiveTranscodeBusy):
		return http.StatusTooManyRequests, err.Error()
	case errors.Is(err, player.ErrFFmpegMissing), errors.Is(err, player.ErrManagerClosed):
		return http.StatusServiceUnavailable, err.Error()
	case errors.Is(err, player.ErrPlaybackUnavailable), errors.Is(err, media.ErrLiveTranscodeDisabled),
		errors.Is(err, media.ErrLiveTranscodeRemux), errors.Is(err, media.ErrNoLiveWorker):
		return http.StatusConflict, err.Error()
	case errors.Is(err, player.ErrStartTimeout):
		return http.StatusGatewayTimeout, err.Error()
	default:
		return http.StatusInternalServerError, player.ErrLiveProcessFailed.Error()
	}
}

func writeLiveError(w http.ResponseWriter, err error) {
	status, msg := liveErrorStatus(err)
	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "5")
	}
	writeError(w, status, msg)
}

func liveSessionForViewer(info player.LiveSessionInfo, user *auth.User) player.LiveSessionInfo {
	if !hasOwnerPrivilege(user) {
		info.DeviceID = ""
	}
	return info
}

func (s *Server) handleHLSStart(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeLiveRequest(w, r)
	if !ok {
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return
	}
	target, status, err := s.resolveLiveTarget(r, user, req.Path, req.RootID)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	ir, status, err := inspectLiveTarget(r.Context(), target)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	policy := media.LoadLiveTranscodePolicy(r.Context(), s.db)
	caps := clientCapsFor(r, req)
	caps.SupportsHLS = true
	caps.ForceTranscode = req.ForceTranscode
	d := player.DecidePlayback(ir, caps, policy)
	if d.Mode == player.ModeUnavailable {
		writeError(w, http.StatusConflict, d.Reason)
		return
	}
	if d.Mode == player.ModeDirectPlay {
		d.Mode = player.ModeDirectStream
		d.CopyVideo = true
		d.Delivery = player.DeliveryHLS
		d.Reason = "remuxing to HLS for smooth playback"
	}
	maxStreams := 0
	if !hasOwnerPrivilege(user) {
		maxStreams = auth.ClampMaxStreams(user.MaxStreams)
	}
	info, err := s.liveTranscode.StartHLS(r.Context(), player.LiveStartRequest{
		UserID: user.ID, Username: user.Username, AbsPath: target.full, RelPath: target.rel,
		Source: ir, Decision: d, Policy: policy, StartS: req.StartS, MaxStreams: maxStreams,
	})
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		writeLiveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": liveSessionForViewer(info, user), "decision": d})
}

func (s *Server) handleHLSPlaylist(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
		if user != nil && s.liveTranscode != nil {
			s.liveTranscode.StopUserSessions(user.ID)
		}
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return
	}
	body, err := s.liveTranscode.ServeHLSPlaylist(r.PathValue("id"), user.ID)
	if err != nil {
		if errors.Is(err, player.ErrLiveProcessFailed) {
			writeError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		writeError(w, http.StatusNotFound, player.ErrSessionNotFound.Error())
		return
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(body)
}

func (s *Server) handleHLSSegment(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("segment")
	if !player.ValidSegmentName(name) {
		writeError(w, http.StatusBadRequest, player.ErrInvalidSegmentName.Error())
		return
	}
	// A finished playlist is not fetched again, so segments have to respect bedtime and lockdown too.
	user, _ := auth.UserFromContext(r.Context())
	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
		if user != nil {
			s.liveTranscode.StopUserSessions(user.ID)
		}
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return
	}
	f, fi, err := s.liveTranscode.ServeHLSSegment(r.PathValue("id"), user.ID, name)
	if err != nil {
		if errors.Is(err, player.ErrInvalidSegmentName) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusNotFound, "segment not found")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", player.SegmentContentType(name))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, name, fi.ModTime(), f)
}

func (s *Server) handleHLSStop(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	id := r.PathValue("id")
	var err error
	if hasOwnerPrivilege(user) {
		err = s.liveTranscode.StopSessionAsOwner(id)
	} else {
		err = s.liveTranscode.StopSession(id, user.ID)
	}
	if err != nil {
		writeError(w, http.StatusNotFound, player.ErrSessionNotFound.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "stopped": true})
}

// lazyStreamWriter sends the response headers with the first bytes, so an ffmpeg failure before
// any output can still be answered with an error status.
type lazyStreamWriter struct {
	w     http.ResponseWriter
	rc    *http.ResponseController
	wrote bool
}

const progressiveStreamWriteTimeout = 60 * time.Second

func (l *lazyStreamWriter) Write(p []byte) (int, error) {
	if l.rc != nil {
		_ = l.rc.SetWriteDeadline(time.Now().Add(progressiveStreamWriteTimeout))
	}
	if !l.wrote {
		l.wrote = true
		l.w.Header().Set("Content-Type", "video/mp4")
		l.w.Header().Set("Cache-Control", "no-store")
		l.w.Header().Set("X-Content-Type-Options", "nosniff")
		l.w.WriteHeader(http.StatusOK)
	}
	return l.w.Write(p)
}

func (l *lazyStreamWriter) Flush() { _ = l.rc.Flush() }

// liveStreamStillAllowed re-checks the sign-in and the playback rules of a stream already running.
func (s *Server) liveStreamStillAllowed(r *http.Request, role string) bool {
	allowed := false
	s.auth.Require(func(_ http.ResponseWriter, rr *http.Request) {
		u, ok := auth.UserFromContext(rr.Context())
		if !ok || u == nil || u.Role != role {
			return
		}
		blocked, _, _, _ := s.CheckPlaybackPolicy(rr.Context(), u)
		allowed = !blocked
	})(discardResponse{h: http.Header{}}, r)
	return allowed
}

func (s *Server) handleLiveTranscodeStream(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := livePlaybackRequest{Path: q.Get("path"), RootID: q.Get("root_id"), Quality: q.Get("quality")}
	if v, err := strconv.ParseFloat(strings.TrimSpace(q.Get("start")), 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
		req.StartS = v
	}
	user, _ := auth.UserFromContext(r.Context())
	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return
	}
	target, status, err := s.resolveLiveTarget(r, user, req.Path, req.RootID)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	ir, status, err := inspectLiveTarget(r.Context(), target)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	policy := media.LoadLiveTranscodePolicy(r.Context(), s.db)
	caps := clientCapsFor(r, req)
	caps.SupportsHLS = false
	caps.ForceTranscode = q.Get("force") == "1" || q.Get("force") == "true"
	d := player.DecidePlayback(ir, caps, policy)
	if d.Mode == player.ModeDirectPlay {
		d.Mode = player.ModeDirectStream
		d.CopyVideo = true
		d.Delivery = player.DeliveryFMP4
	}
	if d.Mode == player.ModeUnavailable {
		writeError(w, http.StatusConflict, d.Reason)
		return
	}
	releaseSlot, ok := s.acquirePlayerStreamSlot(user)
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "Too many concurrent media streams. Close another player tab and try again.")
		return
	}
	defer releaseSlot()
	maxStreams := 0
	if !hasOwnerPrivilege(user) {
		maxStreams = auth.ClampMaxStreams(user.MaxStreams)
	}
	revoked := false
	lw := &touchingLazyStreamWriter{
		lazyStreamWriter: lazyStreamWriter{w: w, rc: http.NewResponseController(w)},
		check: func() bool {
			revoked = !s.liveStreamStillAllowed(r, user.Role)
			return !revoked
		},
	}
	err = s.liveTranscode.StreamFMP4(r.Context(), lw, player.LiveStartRequest{
		UserID: user.ID, Username: user.Username, MaxStreams: maxStreams, AbsPath: target.full, RelPath: target.rel,
		Source: ir, Decision: d, Policy: policy, StartS: req.StartS,
	})
	if revoked {
		if !lw.wrote {
			writeError(w, http.StatusForbidden, "playback is no longer allowed")
			return
		}
		// A normal end would make the player think the film finished and start the next episode.
		panic(http.ErrAbortHandler)
	}
	if err != nil && r.Context().Err() == nil {
		if !lw.wrote {
			writeLiveError(w, err)
			return
		}
		// Headers and partial bytes were already sent; abort the HTTP stream so the
		// player treats a mid-stream transcode failure as an error rather than normal EOF.
		panic(http.ErrAbortHandler)
	}
}

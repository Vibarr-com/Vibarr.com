package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/player"
)

// appleDeviceCaps returns default Apple AVPlayer capabilities (MP4 + HEVC hvc1 + H.264 + HLS)
// overridden by any explicit client capability fields.
func appleDeviceCaps(quality string, maxBitrateKbps int, hevc, av1 *bool) player.ClientCaps {
	caps := player.ClientCaps{
		ContainerMP4:   true,
		SupportsHLS:    true,
		SupportsHEVC:   true,
		SupportsAV1:    false,
		IsAppleSafari:  true,
		MaxBitrateKbps: maxBitrateKbps,
		QualityPreset:  strings.TrimSpace(quality),
	}
	if hevc != nil {
		caps.SupportsHEVC = *hevc
	}
	if av1 != nil {
		caps.SupportsAV1 = *av1
	}
	return caps
}

func (s *Server) resolveWatchV1LiveFile(r *http.Request, itemID string) (liveTarget, string, int, string, error) {
	authed, _ := watchDeviceFromContext(r.Context())
	target, _, ok, err := s.resolveLocalWatchV1Target(r.Context(), r, authed.User, itemID)
	if err != nil {
		logInternalWatchError("hls resolve", err)
		return liveTarget{}, "", http.StatusInternalServerError, errCodeInternal, fmt.Errorf("could not open media item")
	}
	if !ok {
		return liveTarget{}, "", http.StatusNotFound, errCodeItemNotFound, fmt.Errorf("media item not found")
	}
	full, err := player.SafeResolve(target.RootDir, target.RelPath)
	if err != nil {
		logInternalWatchError("hls path", err)
		return liveTarget{}, "", http.StatusForbidden, errCodeForbidden, fmt.Errorf("media path not allowed")
	}
	fi, err := os.Stat(full)
	if err != nil || !fi.Mode().IsRegular() {
		return liveTarget{}, "", http.StatusNotFound, errCodeItemNotFound, fmt.Errorf("media file not found")
	}
	return liveTarget{
		full:  full,
		rel:   target.RelPath,
		scope: target.Scope,
	}, target.RootDir, http.StatusOK, "", nil
}

// handleWatchV1PlayInfo probes actual codecs, audio tracks, and playback mode for a paired Apple/mobile device.
func (s *Server) handleWatchV1PlayInfo(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(r.URL.Query().Get("item"))
	if itemID == "" || len(itemID) > maxWatchItemIDLen {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "item is required")
		return
	}
	target, rootDir, status, code, err := s.resolveWatchV1LiveFile(r, itemID)
	if err != nil {
		writeErrorCode(w, status, code, err.Error())
		return
	}
	ir, status, err := inspectLiveTarget(r.Context(), target)
	if err != nil {
		writeErrorCode(w, status, errCodeInternal, err.Error())
		return
	}
	policy := media.LoadLiveTranscodePolicy(r.Context(), s.db)
	caps := appleDeviceCaps(r.URL.Query().Get("quality"), 0, nil, nil)
	d := player.DecidePlayback(ir, caps, policy)

	ffmpegOK := hasFFmpegBinary()
	stream := map[string]any{}
	if d.Mode == player.ModeDirectPlay {
		stream["direct_url"] = "/api/v1/watch/v1/stream?item=" + url.QueryEscape(itemID)
	}
	if policy.Enabled && ffmpegOK && d.Mode != player.ModeUnavailable {
		stream["hls_start_url"] = "/api/v1/watch/v1/hls/start"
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
	rawSubs := player.SidecarSubtitles(rootDir, target.rel)
	sidecars := make([]watchV1Subtitle, 0, len(rawSubs))
	for idx, sp := range rawSubs {
		sidecars = append(sidecars, watchV1Subtitle{
			Index: idx,
			Label: filepath.Base(sp),
			Ext:   strings.TrimPrefix(strings.ToLower(filepath.Ext(sp)), "."),
			URL:   fmt.Sprintf("/api/v1/watch/v1/subtitle?item=%s&sub=%d", url.QueryEscape(itemID), idx),
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"item_id":         itemID,
		"mode":            d.Mode,
		"reason":          d.Reason,
		"decision":        d,
		"stream":          stream,
		"quality_options": player.QualityOptions(ir),
		"live_enabled":    policy.Enabled,
		"media": map[string]any{
			"container":    ir.Container,
			"duration_s":   ir.DurationSeconds,
			"size_bytes":   ir.SizeBytes,
			"bitrate_kbps": ir.BitrateBps / 1000,
			"video":        video,
			"audio":        audio,
			"subtitles":    sidecars,
		},
	})
}

// handleWatchV1HLSStart starts a seekable HLS Live Transcode or Direct Stream session for a paired
// iOS/Apple device and returns a signed playlist_url so AVPlayer and AirPlay work with zero cookies.
func (s *Server) handleWatchV1HLSStart(w http.ResponseWriter, r *http.Request) {
	authed, _ := watchDeviceFromContext(r.Context())
	if watchRequestIsSigned(r.Context()) {
		writeErrorCode(w, http.StatusForbidden, errCodeForbidden, "a playback link cannot start a new HLS session")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		Item           string  `json:"item"`
		ItemID         string  `json:"item_id"`
		Quality        string  `json:"quality"`
		StartS         float64 `json:"start_s"`
		MaxBitrateKbps int     `json:"max_bitrate_kbps"`
		ForceTranscode bool    `json:"force_transcode"`
		HEVC           *bool   `json:"hevc"`
		AV1            *bool   `json:"av1"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "invalid JSON body")
		return
	}
	itemID := strings.TrimSpace(body.Item)
	if itemID == "" {
		itemID = strings.TrimSpace(body.ItemID)
	}
	if itemID == "" || len(itemID) > maxWatchItemIDLen {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, "item is required")
		return
	}
	if body.StartS < 0 {
		body.StartS = 0
	}
	if body.MaxBitrateKbps < 0 {
		body.MaxBitrateKbps = 0
	}

	target, _, status, code, err := s.resolveWatchV1LiveFile(r, itemID)
	if err != nil {
		writeErrorCode(w, status, code, err.Error())
		return
	}
	ir, status, err := inspectLiveTarget(r.Context(), target)
	if err != nil {
		writeErrorCode(w, status, errCodeInternal, err.Error())
		return
	}
	policy := media.LoadLiveTranscodePolicy(r.Context(), s.db)
	caps := appleDeviceCaps(body.Quality, body.MaxBitrateKbps, body.HEVC, body.AV1)
	caps.ForceTranscode = body.ForceTranscode
	d := player.DecidePlayback(ir, caps, policy)
	if d.Mode == player.ModeUnavailable {
		writeErrorCode(w, http.StatusConflict, errCodeRemuxUnavailable, d.Reason)
		return
	}
	if d.Mode == player.ModeDirectPlay {
		d.Mode = player.ModeDirectStream
		d.CopyVideo = true
		d.Delivery = player.DeliveryHLS
		d.Reason = "remuxing to HLS for seekable playback"
	}

	maxStreams := 0
	if !hasOwnerPrivilege(authed.User) {
		maxStreams = auth.ClampMaxStreams(authed.User.MaxStreams)
	}
	info, err := s.liveTranscode.StartHLS(r.Context(), player.LiveStartRequest{
		UserID: authed.User.ID, Username: authed.User.Username, AbsPath: target.full, RelPath: target.rel,
		Source: ir, Decision: d, Policy: policy, StartS: body.StartS, MaxStreams: maxStreams,
	})
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		writeLiveError(w, err)
		return
	}

	ttl := watchSignedDefaultTTL
	if remSec := ir.DurationSeconds - body.StartS; remSec > 0 {
		needed := time.Duration(int64(remSec)+1)*time.Second + 2*time.Hour
		if needed > ttl {
			ttl = needed
		}
		if ttl > 12*time.Hour {
			ttl = 12 * time.Hour
		}
	}
	exp := time.Now().UTC().Add(ttl)
	tok, err := s.signWatchClaims(r.Context(), watchSignedClaims{
		DeviceID: authed.Device.ID,
		UserID:   authed.User.ID,
		TP:       authed.Device.TokenPrefix,
		Item:     info.ID,
		Kind:     watchKindHLS,
		Exp:      exp.Unix(),
	})
	if err != nil {
		_ = s.liveTranscode.StopSession(info.ID, authed.User.ID)
		writeErrorCode(w, http.StatusInternalServerError, errCodeInternal, "could not sign HLS playlist URL")
		return
	}

	playlistURL := fmt.Sprintf("/api/v1/watch/v1/hls/%s/index.m3u8?%s=%s",
		url.PathEscape(info.ID), watchSignedParam, url.QueryEscape(tok))
	writeJSON(w, http.StatusOK, map[string]any{
		"session":      liveSessionForViewer(info, authed.User),
		"decision":     d,
		"playlist_url": playlistURL,
		"expires_at":   exp.Format(time.RFC3339),
	})
}

// appendSignedTokenToHLSPlaylist attaches ?st=<token> to #EXT-X-MAP init URIs and every valid
// media segment line so cookie-less players (Apple AVPlayer, AirPlay) can authenticate every request.
func appendSignedTokenToHLSPlaylist(body []byte, token string) []byte {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return body
	}
	suffix := "?" + watchSignedParam + "=" + url.QueryEscape(tok)
	lines := strings.Split(string(body), "\n")
	for i, raw := range lines {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#EXT-X-MAP:") {
			if idx := strings.Index(line, `URI="`); idx >= 0 {
				start := idx + len(`URI="`)
				if end := strings.IndexByte(line[start:], '"'); end > 0 {
					uri := line[start : start+end]
					if player.ValidSegmentName(uri) {
						lines[i] = line[:start] + uri + suffix + line[start+end:]
					}
				}
			}
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if player.ValidSegmentName(trimmed) {
			lines[i] = trimmed + suffix
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

func (s *Server) handleWatchV1HLSPlaylist(w http.ResponseWriter, r *http.Request) {
	authed, _ := watchDeviceFromContext(r.Context())
	body, err := s.liveTranscode.ServeHLSPlaylist(r.PathValue("id"), authed.User.ID)
	if err != nil {
		if errors.Is(err, player.ErrLiveProcessFailed) {
			writeErrorCode(w, http.StatusServiceUnavailable, errCodeInternal, err.Error())
			return
		}
		writeErrorCode(w, http.StatusNotFound, errCodeItemNotFound, player.ErrSessionNotFound.Error())
		return
	}
	if st := strings.TrimSpace(r.URL.Query().Get(watchSignedParam)); st != "" {
		body = appendSignedTokenToHLSPlaylist(body, st)
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(body)
}

func (s *Server) handleWatchV1HLSSegment(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("segment")
	if !player.ValidSegmentName(name) {
		writeErrorCode(w, http.StatusBadRequest, errCodeInvalidRequest, player.ErrInvalidSegmentName.Error())
		return
	}
	authed, _ := watchDeviceFromContext(r.Context())
	f, fi, err := s.liveTranscode.ServeHLSSegment(r.PathValue("id"), authed.User.ID, name)
	if err != nil {
		writeErrorCode(w, http.StatusNotFound, errCodeItemNotFound, "segment not found")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", player.SegmentContentType(name))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, name, fi.ModTime(), f)
}

func (s *Server) handleWatchV1HLSStop(w http.ResponseWriter, r *http.Request) {
	authed, _ := watchDeviceFromContext(r.Context())
	id := r.PathValue("id")
	if err := s.liveTranscode.StopSession(id, authed.User.ID); err != nil {
		writeErrorCode(w, http.StatusNotFound, errCodeItemNotFound, player.ErrSessionNotFound.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "stopped": true})
}

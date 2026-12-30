package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/torrent"
)

const maxManualTorrentTitle = 300

// nativeTorrentAddBodyCap fits the 1 MB .torrent file the settings page accepts: base64 adds a
// third, and the JSON around it needs a little room.
const nativeTorrentAddBodyCap int64 = 2 << 20

// nativeTorrentView is the settings answer: config, live engine stats and the VPN gate. Owner only.
func (s *Server) nativeTorrentView(r *http.Request) map[string]any {
	ctx := r.Context()
	cfg := s.downloads.TorrentSettings(ctx)
	eng := s.downloads.BuiltInTorrent(ctx)
	required := s.downloads.BuiltInTorrentNeedsVPN(ctx, cfg)
	vpnOK, vpnReason := true, ""
	if required {
		vpnOK, vpnReason = false, "the VPN kill switch is not set up"
		if s.vpnGuard != nil {
			vpnOK, vpnReason = s.vpnGuard.TunnelUp(ctx)
		}
	}
	return map[string]any{
		"config":   cfg,
		"stats":    eng.Stats(),
		"torrents": eng.List(),
		"vpn":      map[string]any{"required": required, "forced": required && !cfg.RequireVPN, "ok": vpnOK, "reason": vpnReason},
	}
}

func (s *Server) handleNativeTorrentSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.nativeTorrentView(r))
}

// handleSaveNativeTorrentSettings validates and saves the settings and applies them live. Fields
// left out keep their saved values.
func (s *Server) handleSaveNativeTorrentSettings(w http.ResponseWriter, r *http.Request) {
	cfg := s.downloads.TorrentSettings(r.Context())
	if !decodeStrict(w, r, 16<<10, &cfg) {
		return
	}
	if _, err := s.downloads.SaveTorrentSettings(r.Context(), cfg); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.nativeTorrentView(r))
}

// handleAddNativeTorrent adds a magnet link or a base64 .torrent file to the built-in engine.
func (s *Server) handleAddNativeTorrent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Magnet        string `json:"magnet"`
		TorrentBase64 string `json:"torrent_base64"`
		Category      string `json:"category"`
		Title         string `json:"title"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, nativeTorrentAddBodyCap)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "The torrent file is too large (max 1 MB).")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	magnet, b64 := strings.TrimSpace(in.Magnet), strings.TrimSpace(in.TorrentBase64)
	if (magnet == "") == (b64 == "") {
		writeError(w, http.StatusBadRequest, "send either magnet or torrent_base64")
		return
	}
	title := strings.TrimSpace(in.Title)
	category := strings.TrimSpace(in.Category)
	if len(title) > maxManualTorrentTitle || len(category) > 64 {
		writeError(w, http.StatusBadRequest, "title or category is too long")
		return
	}
	var file []byte
	if b64 != "" {
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(raw) == 0 || len(raw) > torrent.MaxTorrentFileBytes {
			writeError(w, http.StatusBadRequest, "torrent_base64 is not a valid base64 .torrent file")
			return
		}
		file = raw
	} else if !strings.HasPrefix(strings.ToLower(magnet), "magnet:?") {
		writeError(w, http.StatusBadRequest, "magnet must be a magnet: link")
		return
	}
	ctx := downloads.WithGrabSource(r.Context(), "manual_torrent")
	st, err := s.downloads.AddBuiltInTorrent(ctx, magnet, file, title, category)
	if err != nil {
		if writeTorrentKillSwitchError(w, err) {
			return
		}
		switch {
		case errors.Is(err, torrent.ErrDisabled), errors.Is(err, torrent.ErrClosed),
			errors.Is(err, torrent.ErrTooMany), errors.Is(err, downloads.ErrReleaseBlocklisted):
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusBadRequest, downloads.RedactError(err))
		}
		return
	}
	writeJSON(w, http.StatusCreated, st)
}

func (s *Server) handleNativeTorrentAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := s.downloads.ControlBuiltInTorrent(r.Context(), r.PathValue("hash"), action)
		if err != nil {
			writeNativeTorrentError(w, err)
			return
		}
		st, _ := s.downloads.BuiltInTorrent(r.Context()).Get(strings.ToLower(r.PathValue("hash")))
		writeJSON(w, http.StatusOK, st)
	}
}

func (s *Server) handleRemoveNativeTorrent(w http.ResponseWriter, r *http.Request) {
	del := r.URL.Query().Get("delete_files")
	deleteFiles := del == "1" || strings.EqualFold(del, "true")
	if err := s.downloads.RemoveBuiltInTorrent(r.Context(), r.PathValue("hash"), deleteFiles); err != nil {
		writeNativeTorrentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted_files": deleteFiles})
}

func writeNativeTorrentError(w http.ResponseWriter, err error) {
	if writeTorrentKillSwitchError(w, err) {
		return
	}
	switch {
	case errors.Is(err, torrent.ErrNotFound):
		writeError(w, http.StatusNotFound, "torrent not found")
	case strings.Contains(err.Error(), "external_id"):
		writeError(w, http.StatusBadRequest, "hash must be a 40-character hex infohash")
	default:
		writeError(w, http.StatusConflict, downloads.RedactError(err))
	}
}

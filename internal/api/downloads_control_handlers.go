package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/importer"
)

func (s *Server) handleLiveDownloads(w http.ResponseWriter, r *http.Request) {
	if rejectKid(w, r) {
		return
	}
	ctx := r.Context()
	user, _ := auth.UserFromContext(ctx)
	mode, _ := downloads.EffectiveDownloadMode(ctx, s.db)
	torrentsEnabled := downloads.ModeAllowsProtocol(mode, "torrent")
	usenetEnabled := downloads.ModeAllowsProtocol(mode, "usenet")

	// One combined read shared by every open Activity page (see downloads.SharedLiveView).
	view := s.downloads.SharedLiveView(ctx)
	rawItems, pollErrs, completed, speedLimits := view.Items, view.Errors, view.Completed, view.SpeedLimits

	protoOK := func(kind string) bool {
		if downloads.ProtocolForKind(kind) == "torrent" {
			return torrentsEnabled
		}
		return usenetEnabled
	}

	items := make([]downloads.LiveQueueItem, 0, len(rawItems))
	var (
		totalDLKBps      float64
		totalULKBps      float64
		totalRemainingMB float64
		downloadingCnt   int
		unpackingCnt     int
		pausedCnt        int
		stalledCnt       int
		seedingCnt       int
	)
	for _, it := range rawItems {
		if !protoOK(it.Kind) {
			continue
		}
		items = append(items, it)
		totalDLKBps += it.SpeedKBps
		totalULKBps += it.UploadKBps
		totalRemainingMB += it.RemainingMB
		switch it.State {
		case "downloading":
			downloadingCnt++
		case "unpacking", "checking":
			unpackingCnt++
		case "paused":
			pausedCnt++
		case "seeding":
			seedingCnt++
		}
		if it.Stalled {
			stalledCnt++
		}
	}

	failed := []downloads.CompletedDownload{}
	for _, c := range completed {
		if c.Failed && protoOK(c.Kind) {
			failed = append(failed, c)
		}
	}
	if !hasOwnerPrivilege(user) {
		pollErrs = []string{}
	}
	if pollErrs == nil {
		pollErrs = []string{}
	}

	overallETA := int64(0)
	if totalDLKBps > 0 && totalRemainingMB > 0 {
		overallETA = int64((totalRemainingMB * 1024.0) / totalDLKBps)
	}

	// Free disk check on staging dir (fallback to config dir if staging dir hasn't been created yet).
	stagingDir := s.configuredStagingDirCtx(ctx)
	freeDiskGB := -1.0
	if stagingDir != "" {
		if gb, err := diagnostics.FreeSpaceGB(stagingDir); err == nil {
			freeDiskGB = gb
		}
	}
	if freeDiskGB < 0 && s.cfg != nil && s.cfg.ConfigDir != "" {
		if gb, err := diagnostics.FreeSpaceGB(s.cfg.ConfigDir); err == nil {
			freeDiskGB = gb
		}
	}
	diskFloorGB := 10.0
	var rawFloor string
	if s.db.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'disk_floor_gb'").Scan(&rawFloor) == nil {
		var parsed float64
		if json.Unmarshal([]byte(rawFloor), &parsed) == nil && parsed > 0 {
			diskFloorGB = parsed
		}
	}

	strikes, _ := s.downloads.ListSwaparrStrikes(ctx)
	cfg := s.downloads.GetSwaparrConfig(ctx)
	writeJSON(w, http.StatusOK, map[string]any{
		"items":            items,
		"failed":           failed,
		"errors":           pollErrs,
		"speed_limits":     speedLimits,
		"strikes":          strikes,
		"max_strikes":      cfg.MaxStrikes,
		"torrents_enabled": torrentsEnabled,
		"usenet_enabled":   usenetEnabled,
		"free_disk_gb":     freeDiskGB,
		"disk_floor_gb":    diskFloorGB,
		"stats": map[string]any{
			"total_download_kbps": totalDLKBps,
			"total_upload_kbps":   totalULKBps,
			"total_remaining_mb":  totalRemainingMB,
			"overall_eta_s":       overallETA,
			"active_count":        len(items),
			"downloading_count":   downloadingCnt,
			"unpacking_count":     unpackingCnt,
			"paused_count":        pausedCnt,
			"stalled_count":       stalledCnt,
			"seeding_count":       seedingCnt,
			"failed_count":        len(failed),
		},
	})
}

func (s *Server) handleControlLiveDownload(w http.ResponseWriter, r *http.Request) {
	if rejectKid(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var in downloads.ControlItemInput
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	res, err := s.downloads.ControlItem(r.Context(), in)
	if err != nil {
		var gateErr *downloads.GateError
		if errors.As(err, &gateErr) {
			writeTorrentKillSwitchError(w, err)
			return
		}
		switch {
		case errors.Is(err, downloads.ErrUnsupportedAction):
			writeError(w, http.StatusUnprocessableEntity, err.Error())
		case errors.Is(err, downloads.ErrProtocolDisabled),
			errors.Is(err, downloads.ErrClientDisabled):
			writeError(w, http.StatusConflict, err.Error())
		case strings.Contains(err.Error(), "external_id"),
			strings.Contains(err.Error(), "client_id"),
			strings.Contains(err.Error(), "action must be"),
			strings.Contains(err.Error(), "priority must be"):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusBadGateway, err.Error())
		}
		return
	}
	_, _ = s.events.Publish(r.Context(), "download.controlled", map[string]any{
		"action": res.Action, "client_id": in.ClientID, "detail": res.Detail,
	}, "download_client", strconv.FormatInt(in.ClientID, 10))
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleBulkLiveDownloads(w http.ResponseWriter, r *http.Request) {
	if rejectKid(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<10)
	var in struct {
		ClientID int64  `json:"client_id"`
		Action   string `json:"action"` // pause_all | resume_all
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	res, err := s.downloads.ControlBulk(r.Context(), in.ClientID, in.Action)
	if err != nil {
		switch {
		case errors.Is(err, downloads.ErrProtocolDisabled), errors.Is(err, downloads.ErrClientDisabled),
			strings.Contains(err.Error(), "no enabled download clients"):
			writeError(w, http.StatusConflict, err.Error())
		case strings.Contains(err.Error(), "action must be"):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusBadGateway, err.Error())
		}
		return
	}
	_, _ = s.events.Publish(r.Context(), "download.bulk_controlled", map[string]any{
		"action": res.Action, "client_id": in.ClientID, "detail": res.Detail,
	}, "download_client", strconv.FormatInt(in.ClientID, 10))
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSpeedLimitLiveDownloads(w http.ResponseWriter, r *http.Request) {
	if rejectKid(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<10)
	var in downloads.SpeedLimitInput
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	res, err := s.downloads.ControlSpeedLimit(r.Context(), in)
	if err != nil {
		switch {
		case errors.Is(err, downloads.ErrProtocolDisabled), errors.Is(err, downloads.ErrClientDisabled),
			strings.Contains(err.Error(), "no enabled download clients"):
			writeError(w, http.StatusConflict, err.Error())
		case strings.Contains(err.Error(), "limit_kbps"):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusBadGateway, err.Error())
		}
		return
	}
	_, _ = s.events.Publish(r.Context(), "download.speed_limit", map[string]any{
		"client_id": in.ClientID, "limit_kbps": in.LimitKBps, "detail": res.Detail,
	}, "download_client", strconv.FormatInt(in.ClientID, 10))
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleStagingHealth(w http.ResponseWriter, r *http.Request) {
	if rejectKid(w, r) {
		return
	}
	cfgDir := ""
	if s.cfg != nil {
		cfgDir = s.cfg.ConfigDir
	}
	rep, err := s.importer.ScanStagingHealth(r.Context(), cfgDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleStagingCleanup(w http.ResponseWriter, r *http.Request) {
	if rejectKid(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var in importer.StagingCleanupInput
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	cfgDir := ""
	if s.cfg != nil {
		cfgDir = s.cfg.ConfigDir
	}
	res, err := s.importer.StagingCleanup(r.Context(), cfgDir, in)
	if err != nil {
		switch {
		case errors.Is(err, importer.ErrCleanupInvalidMode),
			strings.Contains(err.Error(), "finding id"):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, importer.ErrCleanupBlocked),
			errors.Is(err, importer.ErrStagingUnsafe),
			errors.Is(err, importer.ErrOverlapConfig):
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDownloadPathDiagnostics(w http.ResponseWriter, r *http.Request) {
	if rejectKid(w, r) {
		return
	}
	ctx := r.Context()
	stagingDir := s.configuredStagingDirCtx(ctx)
	rep := s.downloads.DiagnoseClientPaths(ctx, stagingDir)
	// Real staging -> media hardlink probe: tells the owner up front whether imports will be
	// instant hardlinks or slow full copies (different filesystems / Docker mounts).
	writeJSON(w, http.StatusOK, struct {
		downloads.PathDiagnosticsReport
		Hardlink importer.HardlinkProbe `json:"hardlink"`
	}{rep, importer.ProbeHardlink(stagingDir, s.configuredMediaDirCtx(ctx))})
}

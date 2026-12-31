package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/importer"
	"github.com/vibarr/vibarr/internal/logring"
	"github.com/vibarr/vibarr/internal/ondemand"
	"github.com/vibarr/vibarr/internal/scheduler"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode/utf8"
)

// persistSettingsPatch writes the TMDB key and the general settings in one transaction, so a
// failure part-way leaves every stored setting as it was.
func (s *Server) persistSettingsPatch(ctx context.Context, patch map[string]any, tmdbKey string, hasTMDBKey bool) (tmdbKeySaved bool, err error) {
	if !hasTMDBKey && len(patch) == 0 {
		return false, nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		tmdbKeySaved = false
		if hasTMDBKey {
			saved, kerr := s.meta.SaveTMDBKeyTx(ctx, tx, tmdbKey)
			if kerr != nil {
				return kerr
			}
			tmdbKeySaved = saved
		}
		keys := make([]string, 0, len(patch))
		for k := range patch {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			raw, merr := json.Marshal(patch[k])
			if merr != nil {
				return fmt.Errorf("encode setting %s: %w", k, merr)
			}
			if _, xerr := tx.ExecContext(ctx,
				"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', ?, ?, ?) "+
					"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at",
				k, string(raw), now,
			); xerr != nil {
				return xerr
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return tmdbKeySaved, nil
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.buildSettingsPayload(r))
}

func (s *Server) handlePatchSettings(w http.ResponseWriter, r *http.Request) {
	var patch map[string]any
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	// Defer TMDB key update until the entire settings patch passes validation so invalid requests never partially mutate state.
	var pendingTMDBKey string
	hasPendingTMDBKey := false
	if rawKey, exists := patch["tmdb_api_key"]; exists {
		sKey, ok := rawKey.(string)
		if !ok {
			writeError(w, http.StatusBadRequest, "tmdb_api_key must be a string")
			return
		}
		pendingTMDBKey = sKey
		hasPendingTMDBKey = true
		delete(patch, "tmdb_api_key")
	}
	var authModeConfirm string
	if rawConfirm, exists := patch["auth_mode_confirm"]; exists {
		if sConfirm, ok := rawConfirm.(string); ok {
			authModeConfirm = strings.TrimSpace(sConfirm)
		}
		delete(patch, "auth_mode_confirm")
	}
	for k := range patch {
		low := strings.ToLower(strings.TrimSpace(k))
		if strings.HasPrefix(low, "smtp_") || strings.HasPrefix(low, "email_") {
			writeError(w, http.StatusBadRequest, "SMTP settings must be configured via /api/v1/email/config")
			return
		}
		if k == "confirm_stop" || k == "has_tmdb_api_key" || k == "download_mode_source" || k == "torrents_enabled" || k == "usenet_enabled" ||
			k == "media_dir_default" || k == "staging_dir_default" {
			continue
		}
		if !allowedGeneralSettingKeys[k] {
			writeError(w, http.StatusBadRequest, "unknown setting key: "+k)
			return
		}
	}
	for k := range boolSettingKeys {
		if v, exists := patch[k]; exists {
			if _, ok := v.(bool); !ok {
				writeError(w, http.StatusBadRequest, k+" must be a boolean")
				return
			}
		}
	}
	if field, msg := normalizeGeneralFields(patch); field != "" {
		writeFieldError(w, field, msg)
		return
	}
	if err := s.checkLibrarySettingPaths(r.Context(), patch); err != nil {
		writeLibraryError(w, err)
		return
	}
	if v, exists := patch[iptvMemberStreamsKey]; exists && !validIPTVMemberStreams(v) {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("%s must be a whole number from 1 to %d", iptvMemberStreamsKey, iptvMemberStreamsMax))
		return
	}
	if rawHM, exists := patch["hosting_mode"]; exists {
		sHM, ok := rawHM.(string)
		if !ok {
			writeError(w, http.StatusBadRequest, "hosting_mode must be personal or household")
			return
		}
		sHM = strings.ToLower(strings.TrimSpace(sHM))
		if sHM != "personal" && sHM != "household" {
			writeError(w, http.StatusBadRequest, "hosting_mode must be personal or household")
			return
		}
		patch["hosting_mode"] = sHM
		if _, explicit := patch["requests_for_members"]; !explicit {
			patch["requests_for_members"] = (sHM == "household")
		}
	}
	if rawScope, exists := patch["media_scope"]; exists {
		sScope, ok := rawScope.(string)
		if !ok {
			writeError(w, http.StatusBadRequest, "media_scope must be both, movies, tv, or none")
			return
		}
		sScope = strings.ToLower(strings.TrimSpace(sScope))
		if sScope != "both" && sScope != "movies" && sScope != "tv" && sScope != "none" {
			writeError(w, http.StatusBadRequest, "media_scope must be both, movies, tv, or none")
			return
		}
		patch["media_scope"] = sScope
	}
	var nextDeliveryMode string
	if rawDelivery, exists := patch["delivery_mode"]; exists {
		sDel, ok := rawDelivery.(string)
		if !ok {
			writeError(w, http.StatusBadRequest, "delivery_mode must be both, ondemand, or download")
			return
		}
		normDel, valid := ondemand.NormalizeDeliveryMode(sDel)
		if !valid {
			writeError(w, http.StatusBadRequest, "delivery_mode must be both, ondemand, or download")
			return
		}
		patch["delivery_mode"] = normDel
		nextDeliveryMode = normDel
	}
	if rawShell, exists := patch["ui_shell_mode"]; exists {
		sMode, ok := rawShell.(string)
		if !ok {
			writeError(w, http.StatusBadRequest, "ui_shell_mode must be classic or desktop")
			return
		}
		sMode = strings.ToLower(strings.TrimSpace(sMode))
		if sMode != "classic" && sMode != "desktop" {
			writeError(w, http.StatusBadRequest, "ui_shell_mode must be classic or desktop")
			return
		}
		if sMode == "desktop" {
			if s.cfg.Features.DisableDesktop {
				writeError(w, http.StatusForbidden, "Desktop Mode is disabled by server environment configuration (VIBARR_DISABLE_DESKTOP)")
				return
			}
			if s.isDesktopLockedOff(r.Context()) {
				writeError(w, http.StatusForbidden, "Desktop Mode was locked off during setup and cannot be turned on again, not even in Settings.")
				return
			}
		}
		patch["ui_shell_mode"] = sMode
	}
	if rawDone, exists := patch["setup_completed"]; exists {
		doneVal, _ := rawDone.(bool)
		if !doneVal && s.isSetupCompleted(r.Context()) {
			writeError(w, http.StatusForbidden, "setup_completed cannot be reverted after initial setup")
			return
		}
	}
	if rawLock, exists := patch["desktop_locked_off"]; exists {
		lockVal, _ := rawLock.(bool)
		if !lockVal && s.isSetupCompleted(r.Context()) && s.isDesktopLockedOff(r.Context()) {
			writeError(w, http.StatusForbidden, "Desktop Mode was locked off during setup and cannot be turned on again, not even in Settings.")
			return
		}
		if lockVal {
			patch["ui_shell_mode"] = "classic"
		}
	}
	if _, exists := patch["owner_reset_file_enabled"]; exists {
		if s.isSetupCompleted(r.Context()) {
			writeError(w, http.StatusForbidden, "Local file password reset can only be configured during initial setup and cannot be changed afterward.")
			return
		}
	}
	if rawPinned, exists := patch["desktop_pinned_apps"]; exists {
		if s.cfg.Features.DisablePinnedApps {
			writeError(w, http.StatusForbidden, "Pinned Web Apps are disabled by server environment configuration (VIBARR_DISABLE_PINNED_APPS)")
			return
		}
		cleaned, errMsg := validateDesktopPinnedApps(rawPinned)
		if errMsg != "" {
			writeError(w, http.StatusBadRequest, errMsg)
			return
		}
		patch["desktop_pinned_apps"] = cleaned
	}
	if rawIPTV, exists := patch["module_iptv"]; exists {
		if on, _ := rawIPTV.(bool); on && s.cfg.Features.DisableIPTV {
			writeError(w, http.StatusForbidden, "Live TV (IPTV) is disabled by server environment configuration (VIBARR_DISABLE_IPTV)")
			return
		}
	}
	if rawPrefs, exists := patch["desktop_prefs"]; exists {
		cleaned, errMsg := validateDesktopPrefs(rawPrefs)
		if errMsg != "" {
			writeError(w, http.StatusBadRequest, errMsg)
			return
		}
		patch["desktop_prefs"] = cleaned
	}
	if rawNotes, exists := patch["desktop_notes"]; exists {
		cleaned, errMsg := validateDesktopNotes(rawNotes)
		if errMsg != "" {
			writeError(w, http.StatusBadRequest, errMsg)
			return
		}
		patch["desktop_notes"] = cleaned
	}
	if rawAnn, exists := patch["server_announcement"]; exists {
		sAnn, ok := rawAnn.(string)
		if !ok {
			writeFieldError(w, "server_announcement", "The announcement must be text.")
			return
		}
		sAnn = strings.ReplaceAll(sAnn, "\r\n", "\n")
		sAnn = strings.Map(func(r rune) rune {
			if r == '\n' {
				return ' '
			}
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, strings.TrimSpace(sAnn))
		if utf8.RuneCountInString(sAnn) > 400 {
			writeFieldError(w, "server_announcement", "The announcement must be 400 characters or fewer.")
			return
		}
		patch["server_announcement"] = sAnn
	}
	if rawURL, exists := patch["support_link_url"]; exists {
		sURL, ok := rawURL.(string)
		if !ok {
			writeFieldError(w, "support_link_url", "The support link must be text.")
			return
		}
		sURL = strings.TrimSpace(sURL)
		if sURL != "" {
			if len(sURL) > 256 || strings.ContainsAny(sURL, " \t\r\n") {
				writeFieldError(w, "support_link_url", "Enter one https:// link with no spaces, 256 characters or fewer.")
				return
			}
			parsed, uerr := url.Parse(sURL)
			if uerr != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" || parsed.User != nil {
				writeFieldError(w, "support_link_url", "The support link must start with https:// and include a site name.")
				return
			}
		}
		patch["support_link_url"] = sURL
	}
	if rawLbl, exists := patch["support_link_label"]; exists {
		sLbl, ok := rawLbl.(string)
		if !ok {
			writeFieldError(w, "support_link_label", "The button label must be text.")
			return
		}
		sLbl = strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, strings.TrimSpace(sLbl))
		if utf8.RuneCountInString(sLbl) > 32 {
			writeFieldError(w, "support_link_label", "The button label must be 32 characters or fewer.")
			return
		}
		patch["support_link_label"] = sLbl
	}
	if rawMaps, exists := patch["remote_path_maps"]; exists {
		b, _ := json.Marshal(rawMaps)
		var parsed []importer.PathMap
		if err := json.Unmarshal(b, &parsed); err != nil {
			writeError(w, http.StatusBadRequest, "remote_path_maps must be an array of {remote, local} objects")
			return
		}
		normalized, err := importer.NormalizePathMaps(parsed)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		patch["remote_path_maps"] = normalized
	}
	var nextAuthMode string
	curAuthMode := s.getAuthMode()
	if rawMode, exists := patch["auth_mode"]; exists {
		m, ok := rawMode.(string)
		if !ok {
			writeError(w, http.StatusBadRequest, "auth_mode must be login, local_bypass, no_auth, or proxy_auth")
			return
		}
		m = strings.TrimSpace(m)
		switch m {
		case "login":
		case "proxy_auth":
			if curAuthMode != m {
				caller, ok := auth.UserFromContext(r.Context())
				if !ok || caller == nil || caller.AuthMethod != "session" {
					writeError(w, http.StatusForbidden, "Changing to Proxy Auth requires an interactive owner password session")
					return
				}
			}
			if s.hosting == nil || s.hosting.hasEmptyOrWideProxies() {
				writeError(w, http.StatusBadRequest, "Configure at least one specific Trusted Proxy CIDR (/8 or narrower) under Reverse Proxy & Hosting before enabling Proxy Auth")
				return
			}
		case "local_bypass", "no_auth":
			if curAuthMode != m {
				caller, ok := auth.UserFromContext(r.Context())
				if !ok || caller.AuthMethod != "session" {
					writeError(w, http.StatusForbidden, "Changing to this authentication mode requires an interactive owner password session")
					return
				}
				if authModeConfirm != "UNDERSTAND" {
					writeError(w, http.StatusBadRequest, "Type UNDERSTAND in uppercase to confirm enabling this authentication mode")
					return
				}
			}
		default:
			writeError(w, http.StatusBadRequest, "auth_mode must be login, local_bypass, no_auth, or proxy_auth")
			return
		}
		patch["auth_mode"] = m
		nextAuthMode = m
	}
	effAuthMode := curAuthMode
	if nextAuthMode != "" {
		effAuthMode = nextAuthMode
	}
	if effAuthMode == "no_auth" {
		if nextAuthMode == "no_auth" {
			// Disabling login automatically turns off external member requests and switches to personal mode.
			patch["requests_for_members"] = false
			patch["hosting_mode"] = "personal"
		} else {
			if b, ok := patch["requests_for_members"].(bool); ok && b {
				writeError(w, http.StatusBadRequest, "External member requests cannot be enabled while login is disabled. Re-enable Login Mode first.")
				return
			}
			if hm, ok := patch["hosting_mode"].(string); ok && strings.EqualFold(strings.TrimSpace(hm), "household") {
				writeError(w, http.StatusBadRequest, "Household multi-user mode cannot be enabled while login is disabled. Re-enable Login Mode first.")
				return
			}
		}
	}
	if rawDM, exists := patch["download_mode"]; exists {
		sDM, ok := rawDM.(string)
		if !ok {
			writeError(w, http.StatusBadRequest, "download_mode must be usenet, torrent, or both")
			return
		}
		norm, err := downloads.NormalizeDownloadMode(sDM)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		patch["download_mode"] = norm
	}
	if rawSM, exists := patch["stack_mode"]; exists {
		sSM, ok := rawSM.(string)
		if !ok {
			writeError(w, http.StatusBadRequest, "stack_mode must be vibarr, mixed, or apps_only")
			return
		}
		norm, err := downloads.NormalizeStackMode(sSM)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		patch["stack_mode"] = norm
	}
	if _, exists := patch["downloader_mode"]; exists {
		patch["downloader_mode"] = downloads.DownloaderModeBuiltin
	}
	if err := normalizeRoutingModes(patch); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// In Vibarr Only mode, Discover & Requests is the admin's only way to add/request media,
	// so keep module_requests enabled (non-admin requests_for_members stays freely toggleable).
	effectiveStack := ""
	if sm, ok := patch["stack_mode"].(string); ok {
		effectiveStack = sm
	} else {
		var curRaw string
		if err := s.db.ReadMain().QueryRowContext(r.Context(), `SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'stack_mode'`).Scan(&curRaw); err == nil {
			_ = json.Unmarshal([]byte(curRaw), &effectiveStack)
		}
		if effectiveStack == "" {
			effectiveStack = "vibarr"
		}
	}
	if effectiveStack == "vibarr" {
		if mr, exists := patch["module_requests"]; exists {
			if b, ok := mr.(bool); ok && !b {
				patch["module_requests"] = true
			}
		} else if _, changedStack := patch["stack_mode"]; changedStack {
			patch["module_requests"] = true
		}
	}
	confirmStop := false
	if rawCS, exists := patch["confirm_stop"]; exists {
		b, ok := rawCS.(bool)
		if !ok {
			writeError(w, http.StatusBadRequest, "confirm_stop must be a boolean")
			return
		}
		confirmStop = b
	}
	delete(patch, "confirm_stop")
	delete(patch, "has_tmdb_api_key")
	delete(patch, "download_mode_source")
	delete(patch, "torrents_enabled")
	delete(patch, "usenet_enabled")
	delete(patch, "media_dir_default")
	delete(patch, "staging_dir_default")

	// True protocol cutoff: when this save turns a protocol off, stop its jobs and disable its clients
	// and indexers. Normal switches (nothing running) save straight away; active jobs need confirm_stop.
	nextMode, _ := patch["download_mode"].(string)
	nextStack, _ := patch["stack_mode"].(string)
	var cutoff []string
	if nextMode != "" || nextStack != "" {
		var impact downloads.WorkspaceImpact
		cutoff, impact = s.workspaceSwitchImpact(r.Context(), nextMode, nextStack)
		if impact.ActiveCount > 0 && !confirmStop {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":  "active_operations",
				"detail": fmt.Sprintf("%d active operation(s) on the protocol being turned off will be stopped. Confirm to switch.", impact.ActiveCount),
				"impact": impact,
			})
			return
		}
	}
	if len(cutoff) > 0 {
		s.importFinishedDownloads(r.Context())
		res, cerr := s.downloads.CutoffProtocols(r.Context(), cutoff)
		if cerr != nil {
			writeError(w, http.StatusInternalServerError, "failed to turn off "+strings.Join(cutoff, " & ")+" downloads")
			return
		}
		_, _ = s.events.Publish(r.Context(), "settings.protocol_cutoff", map[string]any{
			"protocols": cutoff, "paused_clients": res.PausedClients, "disabled_clients": res.DisabledClients,
			"disabled_indexers": res.DisabledIndexers, "stopped_downloads": res.StoppedDownloads,
			"client_errors": res.ClientErrors,
		}, "settings", "general")
	}

	tmdbKeySaved, err := s.persistSettingsPatch(r.Context(), patch, pendingTMDBKey, hasPendingTMDBKey)
	if err != nil {
		if len(cutoff) > 0 {
			// The cutoff above already ran; saving again completes the switch.
			writeJSON(w, http.StatusInternalServerError, map[string]any{
				"error":  "settings_not_saved_after_cutoff",
				"detail": "The settings were not saved, but " + strings.Join(cutoff, " & ") + " downloads were already turned off. Save again to finish the switch.",
			})
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to save settings")
		return
	}
	if tmdbKeySaved {
		s.meta.ResetCaches(r.Context())
	}
	if nextMode != "" || nextStack != "" {
		s.downloads.TorrentProtocolChanged(r.Context())
	}
	if nextAuthMode != "" {
		s.setAuthMode(nextAuthMode)
	}
	if nextDeliveryMode != "" && s.ondemand != nil {
		ocfg := s.ondemand.Config(r.Context())
		prevDel := ocfg.DeliveryMode
		ocfg.DeliveryMode = nextDeliveryMode
		savedCfg, serr := s.ondemand.SaveConfig(r.Context(), ocfg)
		if serr != nil {
			slog.Warn("could not sync ondemand delivery_mode after settings save", "err", serr)
			// The mode the server acts on did not change: put the general copy back and say so.
			if _, rerr := s.persistSettingsPatch(r.Context(), map[string]any{"delivery_mode": prevDel}, "", false); rerr != nil {
				slog.Warn("could not restore general delivery_mode", "err", rerr)
			}
			writeError(w, http.StatusInternalServerError, "failed to save the delivery mode")
			return
		}
		if !savedCfg.Enabled() {
			s.ondemand.StopAllSessions()
		}
		if prevDel != nextDeliveryMode {
			slog.Info("delivery_mode updated", "from", prevDel, "to", nextDeliveryMode, "endpoint", "general_settings")
		}
	}
	s.syncUnpackToolDirs(r.Context())
	if _, changed := patch["timezone"]; changed {
		s.applyConfiguredTimezone(r.Context())
		if s.scheduler != nil {
			if err := s.scheduler.RecomputeCalendarSchedules(r.Context()); err != nil {
				slog.Warn("could not recompute schedules for new timezone", "err", err)
			}
		}
	}
	for _, key := range []string{"remote_path_maps", "media_dir", "staging_dir"} {
		if _, changed := patch[key]; changed {
			// Imports that failed under the old folders deserve a fresh start under the new ones.
			s.importer.RetryNow(true)
			break
		}
	}
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{"keys": len(patch)}, "settings", "general")
	payload := s.buildSettingsPayload(r)
	if _, mapChanged := patch["remote_path_maps"]; mapChanged {
		if warns := s.pathMapStagingWarnings(r.Context()); len(warns) > 0 {
			payload["warnings"] = warns
		}
	} else if _, stChanged := patch["staging_dir"]; stChanged {
		if warns := s.pathMapStagingWarnings(r.Context()); len(warns) > 0 {
			payload["warnings"] = warns
		}
	}
	writeJSON(w, http.StatusOK, payload)
}

// handleWorkspaceImpact previews a Workspace Mode switch: GET ?download_mode=...&stack_mode=...
func (s *Server) handleWorkspaceImpact(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	nextMode, nextStack := "", ""
	if raw := strings.TrimSpace(q.Get("download_mode")); raw != "" {
		norm, err := downloads.NormalizeDownloadMode(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		nextMode = norm
	}
	if raw := strings.TrimSpace(q.Get("stack_mode")); raw != "" {
		norm, err := downloads.NormalizeStackMode(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		nextStack = norm
	}
	_, impact := s.workspaceSwitchImpact(r.Context(), nextMode, nextStack)
	writeJSON(w, http.StatusOK, map[string]any{
		"disabled_protocols": impact.DisabledProtocols,
		"torrent_active":     impact.TorrentActive,
		"usenet_active":      impact.UsenetActive,
		"active_count":       impact.ActiveCount,
		"requires_confirm":   impact.ActiveCount > 0,
		"client_errors":      impact.ClientErrors,
	})
}

func (s *Server) handleSystemDoctor(w http.ResponseWriter, r *http.Request) {
	// ?fresh=1 (the Doctor page's Re-run button) verifies the databases now instead of accepting a
	// recent pass; the report then shows that result.
	if queryFlag(r.URL.Query(), "fresh") {
		s.db.CheckIntegrity(r.Context())
	}
	writeJSON(w, http.StatusOK, s.runDoctor(r.Context()))
}

func (s *Server) handleDoctorCheckpoint(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	res := diagnostics.CheckpointWAL(ctx, s.db)
	_, _ = s.events.Publish(ctx, "system.wal_checkpoint", res, "system", "sqlite")
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleNetworkLedger(w http.ResponseWriter, r *http.Request) {
	entries, err := s.movies.ListNetworkLedger(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load network ledger")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"outbound_hosts": entries})
}

func (s *Server) handleGetMetadataSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"has_tmdb_api_key": s.meta.HasTMDBKey(r.Context())})
}

func (s *Server) handleSaveMetadataSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TMDBAPIKey string `json:"tmdb_api_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if err := s.meta.SetTMDBKey(r.Context(), body.TMDBAPIKey); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save key")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"has_tmdb_api_key": s.meta.HasTMDBKey(r.Context())})
}

func (s *Server) handleSystemTime(w http.ResponseWriter, r *http.Request) {
	tzName := s.configuredSettingString(r, "timezone", "")
	loc := time.Local
	if tzName != "" {
		if l, err := time.LoadLocation(tzName); err == nil {
			loc = l
			if s.scheduler != nil {
				s.scheduler.SetLocation(l)
			}
		}
	}
	now := time.Now().In(loc)
	writeJSON(w, http.StatusOK, map[string]string{
		"tz":  loc.String(),
		"now": now.Format("15:04"),
		"iso": now.Format(time.RFC3339),
	})
}

func (s *Server) handleListSchedules(w http.ResponseWriter, r *http.Request) {
	list, err := s.scheduler.List(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleUpdateSchedule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid schedule id")
		return
	}
	var in scheduler.UpdateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	updated, err := s.scheduler.Update(r.Context(), id, in)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "schedule not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleRunScheduleNow(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid schedule id")
		return
	}
	if err := s.scheduler.RunNow(r.Context(), id); err != nil {
		if errors.Is(err, scheduler.ErrAlreadyRunning) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "schedule not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"started": true})
}

func (s *Server) handleScheduleHistory(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 && l <= 200 {
		limit = l
	}
	rows, err := s.db.Activity.QueryContext(r.Context(),
		"SELECT id, ts, entity_id, data_json FROM events WHERE type = 'scheduler.run' ORDER BY id DESC LIMIT ?",
		limit,
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	type histRow struct {
		ID   int64          `json:"id"`
		TS   string         `json:"ts"`
		Task string         `json:"task"`
		Data map[string]any `json:"data"`
	}
	out := []histRow{}
	for rows.Next() {
		var h histRow
		var raw string
		if rows.Scan(&h.ID, &h.TS, &h.Task, &raw) == nil {
			h.Data = map[string]any{}
			_ = json.Unmarshal([]byte(raw), &h.Data)
			out = append(out, h)
		}
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetLogConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.logMgr.Status())
}

func (s *Server) handleSaveLogConfig(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var in logring.Config
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if _, err := s.logMgr.SaveConfig(r.Context(), in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.logMgr.Status())
}

func (s *Server) handleClearLogs(w http.ResponseWriter, r *http.Request) {
	s.logMgr.ClearLogs()
	writeJSON(w, http.StatusOK, s.logMgr.Status())
}

func (s *Server) handleTestLogSink(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var body struct {
		SinkType   string `json:"sink_type"`
		SinkTarget string `json:"sink_target"`
		SinkToken  string `json:"sink_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	res := s.logMgr.TestSink(r.Context(), body.SinkType, body.SinkTarget, body.SinkToken)
	writeJSON(w, http.StatusOK, res)
}

// writeFieldError reports a rejected setting together with the key of the field that caused it,
// so the settings screen can show the message next to that field.
func writeFieldError(w http.ResponseWriter, field, msg string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"detail": msg, "field": field})
}

const (
	instanceNameMaxRunes = 64
	diskFloorMinGB       = 1
	diskFloorMaxGB       = 2000
	// The channel archive worker uses only 5 to 720 minutes and falls back to 180 otherwise.
	archiveTimeoutMinMin = 5
	archiveTimeoutMaxMin = 720
)

func stripControlRunes(v string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, v)
}

// normalizeGeneralFields checks the plain scalar general settings and rewrites them in their
// stored form. It returns the offending key and a message when a value cannot be saved.
func normalizeGeneralFields(patch map[string]any) (string, string) {
	if raw, ok := patch["instance_name"]; ok {
		v, isStr := raw.(string)
		if !isStr {
			return "instance_name", "The instance name must be text."
		}
		v = strings.TrimSpace(stripControlRunes(v))
		if v == "" {
			v = "Vibarr"
		}
		if utf8.RuneCountInString(v) > instanceNameMaxRunes {
			return "instance_name", fmt.Sprintf("The instance name must be %d characters or fewer.", instanceNameMaxRunes)
		}
		patch["instance_name"] = v
	}
	if raw, ok := patch["timezone"]; ok {
		v, isStr := raw.(string)
		v = strings.TrimSpace(v)
		if !isStr || v == "" {
			return "timezone", "Choose a time zone."
		}
		if _, err := time.LoadLocation(v); err != nil {
			return "timezone", "Unknown time zone. Pick one from the list or use Detect."
		}
		patch["timezone"] = v
	}
	if raw, ok := patch["disk_floor_gb"]; ok {
		f, isNum := raw.(float64)
		if !isNum || f < diskFloorMinGB || f > diskFloorMaxGB {
			return "disk_floor_gb", fmt.Sprintf("Enter a number of GB from %d to %d.", diskFloorMinGB, diskFloorMaxGB)
		}
	}
	if raw, ok := patch["daily_bandwidth_gb"]; ok {
		if f, isNum := raw.(float64); !isNum || f < 0 || f > 1e6 {
			return "daily_bandwidth_gb", "Enter 0 (no limit) or a positive number of GB."
		}
	}
	if raw, ok := patch["archive_timeout_min"]; ok {
		f, isNum := raw.(float64)
		if !isNum || f != float64(int64(f)) || f < archiveTimeoutMinMin || f > archiveTimeoutMaxMin {
			return "archive_timeout_min", fmt.Sprintf("Enter whole minutes from %d to %d.", archiveTimeoutMinMin, archiveTimeoutMaxMin)
		}
	}
	if raw, ok := patch["ytdlp_path"]; ok {
		v, isStr := raw.(string)
		if !isStr {
			return "ytdlp_path", "The yt-dlp path must be text."
		}
		v = strings.TrimSpace(v)
		if v != "" && (len(v) > 4096 || stripControlRunes(v) != v || !filepath.IsAbs(v)) {
			return "ytdlp_path", "Enter the full path to yt-dlp (for example /usr/local/bin/yt-dlp), or leave it blank."
		}
		patch["ytdlp_path"] = v
	}
	if raw, ok := patch["default_movie_profile"]; ok {
		if v, isStr := raw.(string); !isStr || len(v) > 64 {
			return "default_movie_profile", "Choose a quality profile."
		}
	}
	return "", ""
}

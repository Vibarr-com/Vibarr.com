package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/logring"
	"github.com/vibarr/vibarr/internal/media"
)

// gpuBenchmarkRunnerFn allows tests to inject a fast deterministic Runner without altering DefaultRunner.
var gpuBenchmarkRunnerFn = media.DefaultRunner

// SetGPUBenchmarkRunnerForTest overrides the Runner used by POST /api/v1/media/gpus/benchmark in unit tests.
func SetGPUBenchmarkRunnerForTest(fn func() media.Runner) func() {
	prev := gpuBenchmarkRunnerFn
	if fn == nil {
		gpuBenchmarkRunnerFn = media.DefaultRunner
	} else {
		gpuBenchmarkRunnerFn = fn
	}
	return func() { gpuBenchmarkRunnerFn = prev }
}

// BindCinemaPriorityObserver connects the API server's live playback tracker and timezone setting
// to downloads.Service's non-persistent CinemaPriorityController.
func (s *Server) BindCinemaPriorityObserver() {
	if s == nil || s.downloads == nil {
		return
	}
	ctrl := s.downloads.CinemaPriority()
	if ctrl == nil {
		return
	}
	ctrl.SetStreamObserver(func(ctx context.Context) downloads.ActiveStreamSample {
		streams, _ := s.liveWatchSnapshot(ctx)
		var out downloads.ActiveStreamSample
		for _, st := range streams {
			if st.Paused {
				if st.IsLAN {
					out.LANPaused++
				} else {
					out.RemotePaused++
				}
				continue
			}
			if st.IsLAN {
				out.LANPlaying++
			} else {
				out.RemotePlaying++
			}
		}
		return out
	})
}

// EvaluateCinemaPriority updates the non-persistent runtime download throttle from live stream state.
func (s *Server) EvaluateCinemaPriority(ctx context.Context) downloads.CinemaPriorityStatus {
	if s == nil || s.downloads == nil || s.downloads.CinemaPriority() == nil {
		return downloads.CinemaPriorityStatus{}
	}
	s.BindCinemaPriorityObserver()
	return s.downloads.CinemaPriority().Evaluate(ctx)
}

// RegisterOpsRoutes wires owner-only endpoints for Cinema Priority runtime throttling,
// 10s GPU hardware benchmark, indexer win-rate leaderboard, off-disk encrypted backup mirror,
// scrubbed support bundle preview & export, and launch readiness.
func (s *Server) RegisterOpsRoutes() {
	s.BindCinemaPriorityObserver()

	// Cinema Priority runtime auto-throttle (owner session or admin-scoped owner API key)
	s.handleOwner("GET /api/v1/downloads/cinema-priority", s.handleGetCinemaPriority)
	s.handleOwner("PUT /api/v1/downloads/cinema-priority", s.handlePutCinemaPriority)

	// 10-second GPU hardware transcode benchmark (owner session or admin-scoped owner API key)
	s.handleOwner("POST /api/v1/media/gpus/benchmark", s.handleBenchmarkGPU)

	// Indexer win-rate & reliability leaderboard (owner session or admin-scoped owner API key)
	s.handleOwner("GET /api/v1/indexers/leaderboard", s.handleIndexerLeaderboard)

	// Encrypted off-disk secondary backup mirror (interactive owner password session required)
	s.handleOwner("GET /api/v1/backups/mirror", s.handleGetBackupMirror)
	s.handleOwner("PUT /api/v1/backups/mirror", s.handlePutBackupMirror)
	s.handleOwner("POST /api/v1/backups/mirror/run", s.handleRunBackupMirror)

	// 100%-secret-scrubbed support bundle preview & download (interactive owner password session required)
	s.handleOwner("GET /api/v1/diagnostics/support-bundle/preview", s.handlePreviewSupportBundle)
	s.handleOwner("POST /api/v1/diagnostics/support-bundle", s.handleDownloadSupportBundle)
}

func requireInteractiveOwnerSession(w http.ResponseWriter, r *http.Request, action string) (*auth.User, bool) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok || u == nil || !u.IsOwner() || u.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to "+action+".")
		return nil, false
	}
	return u, true
}

// ── Cinema Priority Runtime Auto-Throttle ─────────────────────────────────────

func (s *Server) handleGetCinemaPriority(w http.ResponseWriter, r *http.Request) {
	st := s.EvaluateCinemaPriority(r.Context())
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handlePutCinemaPriority(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var in downloads.CinemaPriorityConfig
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	valid, err := in.Validate()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	saved, err := downloads.SaveCinemaPriorityConfig(r.Context(), s.db, valid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save cinema priority settings")
		return
	}
	st := s.EvaluateCinemaPriority(r.Context())
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{
		"namespace":           "cinema_priority",
		"enabled":             saved.Enabled,
		"quiet_hours_enabled": saved.QuietHoursEnabled,
	}, "settings", "cinema_priority")
	writeJSON(w, http.StatusOK, st)
}

// ── 10-Second GPU Hardware Transcode Benchmark ────────────────────────────────

func (s *Server) handleBenchmarkGPU(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var body struct {
		Encoder    string `json:"encoder"`
		DevicePath string `json:"device_path"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if s.liveTranscode != nil && s.liveTranscode.Balancer() != nil {
		if snap := s.liveTranscode.Balancer().Snapshot(); snap.TotalActive > 0 {
			writeError(w, http.StatusConflict, "cannot run a GPU benchmark while live playback transcoding is active")
			return
		}
	}
	res, err := media.BenchmarkEncoder(r.Context(), gpuBenchmarkRunnerFn(), s.db, body.Encoder, body.DevicePath)
	if err != nil {
		switch {
		case errors.Is(err, media.ErrInvalidBenchmarkEncoder), errors.Is(err, media.ErrInvalidBenchmarkDevice):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, media.ErrBenchmarkInProgress), errors.Is(err, media.ErrBenchmarkBusy):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, media.ErrBenchmarkCooldown):
			w.Header().Set("Retry-After", "5")
			writeError(w, http.StatusTooManyRequests, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, logring.ScrubString(err.Error()))
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ── Indexer Win-Rate Leaderboard ──────────────────────────────────────────────

func (s *Server) handleIndexerLeaderboard(w http.ResponseWriter, r *http.Request) {
	days := indexers.DefaultLeaderboardDays
	if raw := strings.TrimSpace(r.URL.Query().Get("days")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			writeError(w, http.StatusBadRequest, "days must be a positive integer")
			return
		}
		if parsed > indexers.MaxLeaderboardDays {
			parsed = indexers.MaxLeaderboardDays
		}
		days = parsed
	}
	items, err := indexers.Leaderboard(r.Context(), s.db, days)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load indexer leaderboard")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"days":  days,
		"items": items,
	})
}

// ── Encrypted Off-Disk Secondary Backup Mirror ────────────────────────────────

func (s *Server) handleGetBackupMirror(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireInteractiveOwnerSession(w, r, "view or configure the encrypted backup mirror"); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"config": backup.LoadMirrorConfig(r.Context(), s.db),
		"status": backup.LoadMirrorStatus(r.Context(), s.db),
	})
}

func (s *Server) handlePutBackupMirror(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireInteractiveOwnerSession(w, r, "configure the encrypted backup mirror"); !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var body struct {
		Enabled           bool   `json:"enabled"`
		TargetDir         string `json:"target_dir"`
		KeepLast          int    `json:"keep_last"`
		Passphrase        string `json:"passphrase"`
		PassphraseConfirm string `json:"passphrase_confirm"`
		ClearPassphrase   bool   `json:"clear_passphrase"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if body.PassphraseConfirm != "" && body.Passphrase != body.PassphraseConfirm {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"detail": "passphrases do not match",
			"code":   "passphrase_mismatch",
		})
		return
	}

	if body.Enabled && (body.ClearPassphrase || (body.Passphrase == "" && !backup.LoadMirrorConfig(r.Context(), s.db).HasPassphrase)) {
		writeError(w, http.StatusBadRequest, "a mirror passphrase of at least 12 characters is required when enabling the backup mirror")
		return
	}
	saved, err := backup.SaveMirrorConfig(r.Context(), s.db, s.cfg.ConfigDir, s.cfg.BackupsDir(), backup.MirrorConfig{
		Enabled:         body.Enabled,
		TargetDir:       body.TargetDir,
		KeepLast:        body.KeepLast,
		Passphrase:      body.Passphrase,
		ClearPassphrase: body.ClearPassphrase,
	})
	if err != nil {
		switch {
		case errors.Is(err, backup.ErrMirrorMountTimeout):
			writeError(w, http.StatusGatewayTimeout, err.Error())
		case errors.Is(err, backup.ErrWeakPassphrase), errors.Is(err, backup.ErrMirrorTargetInvalid), errors.Is(err, backup.ErrMirrorTargetOverlap):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "failed to save backup mirror settings")
		}
		return
	}
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{
		"namespace":      "backup_mirror",
		"enabled":        saved.Enabled,
		"keep_last":      saved.KeepLast,
		"has_passphrase": saved.HasPassphrase,
	}, "settings", "backup_mirror")
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"config": saved,
		"status": backup.LoadMirrorStatus(r.Context(), s.db),
	})
}

func (s *Server) handleRunBackupMirror(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireInteractiveOwnerSession(w, r, "run an encrypted backup mirror sync"); !ok {
		return
	}
	cfg := backup.LoadMirrorConfig(r.Context(), s.db)
	if strings.TrimSpace(cfg.TargetDir) == "" {
		writeError(w, http.StatusBadRequest, "configure a backup mirror target folder first")
		return
	}
	if !cfg.HasPassphrase {
		writeError(w, http.StatusBadRequest, "save a mirror encryption passphrase before running a mirror sync")
		return
	}
	if s.backupKDF.Time > 0 {
		kdf := s.backupKDF
		cfg.KDF = &kdf
	}
	res, err := backup.SyncEncryptedMirror(r.Context(), s.db, s.cfg.ConfigDir, s.cfg.BackupsDir(), config.Version, cfg)
	if err != nil {
		switch {
		case errors.Is(err, backup.ErrMirrorInProgress):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, backup.ErrMirrorMountTimeout):
			writeError(w, http.StatusGatewayTimeout, err.Error())
		case errors.Is(err, backup.ErrWeakPassphrase), errors.Is(err, backup.ErrMirrorTargetInvalid), errors.Is(err, backup.ErrMirrorTargetOverlap):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "failed to sync encrypted backup mirror")
		}
		return
	}
	_, _ = s.events.Publish(r.Context(), "system.backup_mirrored", map[string]any{
		"filename":       res.Filename,
		"size_bytes":     res.SizeBytes,
		"pruned":         res.Pruned,
		"mirrored_files": res.MirroredFiles,
	}, "backup", res.Filename)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"result": res,
		"status": backup.LoadMirrorStatus(r.Context(), s.db),
	})
}

// ── 100%-Secret-Scrubbed Support Bundle ───────────────────────────────────────

func (s *Server) supportBundleOptions(ctx context.Context) diagnostics.SupportBundleOptions {
	doc := s.runDoctor(ctx)
	s.setupTokenMu.RLock()
	setupTok := s.setupToken
	s.setupTokenMu.RUnlock()

	var extraSecrets []string
	if setupTok != "" {
		extraSecrets = append(extraSecrets, setupTok)
	}

	return diagnostics.SupportBundleOptions{
		AppVersion: config.Version,
		Doctor: diagnostics.DoctorOptions{
			ConfigDir: s.cfg.ConfigDir,
		},
		DoctorReport: &doc,
		LogRing:      s.logs,
		LogDir:       filepath.Join(s.cfg.ConfigDir, "logs"),
		ExtraSecrets: extraSecrets,
		ExtraRuntimeStats: map[string]any{
			"active_watch_sessions": s.activeWatchSessions(),
			"cinema_priority":       s.EvaluateCinemaPriority(ctx),
		},
	}
}

func (s *Server) handlePreviewSupportBundle(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireInteractiveOwnerSession(w, r, "preview a diagnostic support bundle"); !ok {
		return
	}
	preview, err := diagnostics.PreviewSupportBundle(r.Context(), s.db, s.supportBundleOptions(r.Context()))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build support bundle preview")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, preview)
}

func (s *Server) handleDownloadSupportBundle(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireInteractiveOwnerSession(w, r, "download a diagnostic support bundle"); !ok {
		return
	}
	zipBytes, _, err := diagnostics.BuildSupportBundle(r.Context(), s.db, s.supportBundleOptions(r.Context()))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build support bundle")
		return
	}
	filename := fmt.Sprintf("vibarr_support_bundle_%s.zip", time.Now().UTC().Format("20060102_150405"))
	_, _ = s.events.Publish(r.Context(), "system.support_bundle_exported", map[string]any{
		"filename":   filename,
		"size_bytes": len(zipBytes),
	}, "system", filename)

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(zipBytes)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(zipBytes)
}

func (s *Server) handleLaunchReadiness(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	in := diagnostics.LaunchReadinessInput{
		AuthMode:           s.getAuthMode(),
		BackupsDir:         s.cfg.BackupsDir(),
		ConfigDir:          s.cfg.ConfigDir,
		StagingDir:         s.configuredStagingDirCtx(ctx),
		MediaDir:           s.configuredMediaDirCtx(ctx),
		DiskFloorGB:        10,
		ProbeMediaBinaries: true,
	}
	if s.cloudflare != nil {
		cfCfg, _, _ := s.cloudflare.snapshot()
		in.CloudflareAccessEnabled = cfCfg.IdentityLogin
	}
	var totpOwners, passkeyOwners int
	_ = s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COUNT(*) FROM users WHERE role = 'owner' AND disabled = 0 AND totp_enabled != 0",
	).Scan(&totpOwners)
	_ = s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COUNT(*) FROM passkeys p INNER JOIN users u ON u.id = p.user_id WHERE u.role = 'owner' AND u.disabled = 0",
	).Scan(&passkeyOwners)
	in.OwnerTOTPEnabled = totpOwners > 0
	in.OwnerPasskeyCount = passkeyOwners
	in.OwnerHasSecondFactor = in.OwnerTOTPEnabled || in.OwnerPasskeyCount > 0

	mcfg := backup.LoadMirrorConfig(ctx, s.db)
	mstat := backup.LoadMirrorStatus(ctx, s.db)
	in.BackupMirrorConfigured = mcfg.Enabled && mcfg.HasPassphrase && mcfg.TargetDir != ""
	in.LastMirrorError = mstat.LastError

	effMode, _ := downloads.EffectiveDownloadMode(ctx, s.db)
	in.TorrentsEnabled = downloads.ModeAllowsProtocol(effMode, "torrent")
	in.UsenetEnabled = downloads.ModeAllowsProtocol(effMode, "usenet")
	if s.ondemand != nil {
		in.DeliveryMode = s.ondemand.Config(ctx).DeliveryMode
	}
	if s.vpnGuard != nil {
		sum := s.vpnGuard.PublicHealthSummary(ctx)
		in.VPNKillSwitchEnabled, _ = sum["kill_switch_enabled"].(bool)
		in.VPNHealthy, _ = sum["healthy"].(bool)
		in.VPNStatus, _ = sum["status"].(string)
	}
	if list, err := s.indexers.List(ctx); err == nil {
		for _, ix := range list {
			if ix.Enabled {
				in.EnabledIndexers++
				if ix.HealthStatus == "" || ix.HealthStatus == "healthy" || ix.HealthStatus == "unknown" {
					in.HealthyIndexers++
				}
			}
		}
	}
	if s.library != nil {
		if roots, err := s.library.ListRoots(ctx); err == nil {
			in.MediaRootCount = len(roots)
		}
	}
	if s.hosting != nil {
		hc := s.hosting.getConfig()
		in.TrustedProxyCount = len(hc.TrustedProxies)
		in.CookieSecureMode = hc.CookieSecureMode
		in.HTTPSActive = r.TLS != nil || forwardedProtoIsHTTPS(r)
		in.BehindProxy = len(hc.TrustedProxies) > 0
	}
	writeJSON(w, http.StatusOK, diagnostics.EvaluateLaunchReadiness(in))
}

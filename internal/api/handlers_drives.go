package api

import (
	"context"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/diagnostics"
)

type cloudDriveCapabilities struct {
	OS                string   `json:"os"`
	InDocker          bool     `json:"in_docker"`
	NativeCloudReady  bool     `json:"native_cloud_ready"`
	NativeProviders   []string `json:"native_providers"`
	FuseDevicePresent bool     `json:"fuse_device_present"`
	RcloneAvailable   bool     `json:"rclone_available"`
	FuseMountReady    bool     `json:"fuse_mount_ready"`
	Warnings          []string `json:"warnings"`
	DockerHint        string   `json:"docker_hint,omitempty"`
}

type driveVolumeEntry struct {
	ID             string  `json:"id"`
	Label          string  `json:"label"`
	Path           string  `json:"path"`
	Role           string  `json:"role"` // main | library | staging
	MediaKind      string  `json:"media_kind"`
	IsMain         bool    `json:"is_main"`
	Mounted        bool    `json:"mounted"`
	FreeGB         float64 `json:"free_gb"`
	TotalGB        float64 `json:"total_gb"`
	UsedGB         float64 `json:"used_gb"`
	UsedPct        float64 `json:"used_pct"`
	EstDaysToFull  int     `json:"est_days_to_full"` // -1 when insufficient history or > 3650 days
	LowSpaceAlerts bool    `json:"low_space_alert"`
}

type storageForecast struct {
	WindowDays    int     `json:"window_days"`
	ImportedBytes int64   `json:"imported_bytes"`
	ImportedCount int     `json:"imported_count"`
	AvgGBPerDay   float64 `json:"avg_gb_per_day"`
	PrimaryFreeGB float64 `json:"primary_free_gb"`
	EstDaysToFull int     `json:"est_days_to_full"` // -1 when steady / unknown
}

// detectCloudDriveCapabilities performs strictly read-only host/container capability checks so
// Setup and the Desktop Drives workspace can warn upfront when FUSE cloud mounts are unavailable.
func detectCloudDriveCapabilities() cloudDriveCapabilities {
	inDocker := false
	if _, err := os.Stat("/.dockerenv"); err == nil {
		inDocker = true
	}
	fusePresent := false
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/dev/fuse"); err == nil {
			fusePresent = true
		}
	}
	_, rcloneErr := exec.LookPath("rclone")
	rcloneAvail := rcloneErr == nil
	fuseReady := fusePresent && rcloneAvail

	var warnings []string
	dockerHint := ""
	if !fuseReady {
		if inDocker {
			dockerHint = "--device /dev/fuse --cap-add SYS_ADMIN"
			if !fusePresent && !rcloneAvail {
				warnings = append(warnings,
					"Filesystem cloud mounts (FUSE / rclone) are unavailable inside this container: /dev/fuse is not mapped and rclone is not installed. Native HTTPS cloud storage (S3, Cloudflare R2, Backblaze B2, WebDAV) works with zero extra privileges; to enable FUSE mounts, add --device /dev/fuse --cap-add SYS_ADMIN to your Docker/Unraid container.",
				)
			} else if !fusePresent {
				warnings = append(warnings,
					"FUSE device (/dev/fuse) is not exposed to this container. Add --device /dev/fuse --cap-add SYS_ADMIN in Docker/Unraid to mount cloud drives as local folders, or use zero-privilege native HTTPS cloud backends.",
				)
			} else {
				warnings = append(warnings,
					"rclone is not installed in this container for FUSE cloud mounts. Native HTTPS cloud storage (S3, Cloudflare R2, Backblaze B2, WebDAV) works out of the box without FUSE.",
				)
			}
		} else if runtime.GOOS == "linux" {
			if !fusePresent {
				warnings = append(warnings, "Linux FUSE (/dev/fuse) was not detected. Install fuse3 to mount cloud drives as local folders, or use native HTTPS cloud backends.")
			} else if !rcloneAvail {
				warnings = append(warnings, "Install rclone on the host to mount cloud drives (Google Drive, OneDrive, Dropbox) as local folders, or use native HTTPS cloud storage.")
			}
		} else {
			warnings = append(warnings,
				"Native HTTPS cloud storage (S3, Cloudflare R2, Backblaze B2, WebDAV) is ready on this OS. Local FUSE cloud mounting requires host FUSE drivers and rclone.",
			)
		}
	}
	return cloudDriveCapabilities{
		OS:                runtime.GOOS,
		InDocker:          inDocker,
		NativeCloudReady:  true,
		NativeProviders:   []string{"S3 / MinIO", "Cloudflare R2", "Backblaze B2", "WebDAV"},
		FuseDevicePresent: fusePresent,
		RcloneAvailable:   rcloneAvail,
		FuseMountReady:    fuseReady,
		Warnings:          warnings,
		DockerHint:        dockerHint,
	}
}

func round1(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10) / 10
}

func (s *Server) computeStorageForecast(ctx context.Context, primaryFreeGB float64) storageForecast {
	const windowDays = 30
	since := time.Now().UTC().AddDate(0, 0, -windowDays).Format(time.RFC3339)
	var totalBytes int64
	var cnt int
	if s.db != nil {
		_ = s.db.ReadMain().QueryRowContext(ctx,
			"SELECT COALESCE(SUM(size_bytes), 0), COUNT(*) FROM downloads WHERE state = 'imported' AND size_bytes > 0 AND updated_at >= ?",
			since,
		).Scan(&totalBytes, &cnt)
	}
	avgGBPerDay := 0.0
	if totalBytes > 0 {
		avgGBPerDay = (float64(totalBytes) / (1024 * 1024 * 1024)) / float64(windowDays)
	}
	estDays := -1
	if avgGBPerDay >= 0.05 && primaryFreeGB > 0 {
		d := int(math.Floor(primaryFreeGB / avgGBPerDay))
		if d >= 0 && d <= 3650 {
			estDays = d
		}
	}
	return storageForecast{
		WindowDays:    windowDays,
		ImportedBytes: totalBytes,
		ImportedCount: cnt,
		AvgGBPerDay:   round1(avgGBPerDay),
		PrimaryFreeGB: round1(primaryFreeGB),
		EstDaysToFull: estDays,
	}
}

func (s *Server) isDesktopLockedOff(ctx context.Context) bool {
	return strings.TrimSpace(s.generalSettingRaw(ctx, "desktop_locked_off")) == "true"
}

func (s *Server) isSetupCompleted(ctx context.Context) bool {
	return strings.TrimSpace(s.generalSettingRaw(ctx, "setup_completed")) == "true"
}

func (s *Server) handleDrivesCapabilities(w http.ResponseWriter, _ *http.Request) {
	caps := detectCloudDriveCapabilities()
	if s.cfg.Features.DisableCloudDrives {
		caps.NativeCloudReady = false
		caps.FuseMountReady = false
		caps.NativeProviders = []string{}
		caps.Warnings = []string{"Cloud Drives are disabled by server environment configuration (VIBARR_DISABLE_CLOUD_DRIVES)."}
	}
	writeJSON(w, http.StatusOK, caps)
}

func (s *Server) handleDrivesOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caps := detectCloudDriveCapabilities()
	if s.cfg.Features.DisableCloudDrives {
		caps.NativeCloudReady = false
		caps.FuseMountReady = false
		caps.NativeProviders = []string{}
		caps.Warnings = []string{"Cloud Drives are disabled by server environment configuration (VIBARR_DISABLE_CLOUD_DRIVES)."}
	}
	volumes := make([]driveVolumeEntry, 0, 4)
	var primaryFreeGB float64
	seenPaths := map[string]bool{}

	diskFloorGB := 10.0
	if raw := s.generalSettingRaw(ctx, "disk_floor_gb"); raw != "" {
		// Best-effort floor for low-space badge.
		var f float64
		if _, err := parseFloatJSON(raw, &f); err == nil && f > 0 {
			diskFloorGB = f
		}
	}

	if s.library != nil {
		_ = s.library.EnsureSeeded(ctx)
		if roots, err := s.library.ListRoots(ctx); err == nil {
			for _, rt := range roots {
				cleanPath := filepath.Clean(rt.Path)
				seenPaths[cleanPath] = true
				mounted := false
				if rt.IsMain {
					if fi, serr := os.Stat(rt.Path); serr == nil && fi.IsDir() {
						mounted = true
					}
				} else {
					mounted = s.library.VerifyRootMounted(ctx, string(rt.ID), rt.Path)
				}
				var freeGB, totalGB, usedGB, usedPct float64
				if mounted {
					if fb, tb, derr := diagnostics.DiskSpaceBytes(rt.Path); derr == nil && tb > 0 {
						const gib = 1024.0 * 1024.0 * 1024.0
						freeGB = float64(fb) / gib
						totalGB = float64(tb) / gib
						usedGB = math.Max(0, totalGB-freeGB)
						usedPct = (usedGB / totalGB) * 100.0
					}
				}
				if rt.IsMain {
					primaryFreeGB = freeGB
				}
				role := "library"
				if rt.IsMain {
					role = "main"
				}
				volumes = append(volumes, driveVolumeEntry{
					ID:             string(rt.ID),
					Label:          rt.Label,
					Path:           rt.Path,
					Role:           role,
					MediaKind:      string(rt.MediaKind),
					IsMain:         rt.IsMain,
					Mounted:        mounted,
					FreeGB:         round1(freeGB),
					TotalGB:        round1(totalGB),
					UsedGB:         round1(usedGB),
					UsedPct:        round1(usedPct),
					EstDaysToFull:  -1,
					LowSpaceAlerts: mounted && totalGB > 0 && freeGB <= diskFloorGB*1.5,
				})
			}
		}
	}

	stagingDir := strings.TrimSpace(s.configuredStagingDirCtx(ctx))
	if stagingDir != "" {
		cleanSt := filepath.Clean(stagingDir)
		if !seenPaths[cleanSt] {
			mounted := false
			var freeGB, totalGB, usedGB, usedPct float64
			if fi, serr := os.Stat(stagingDir); serr == nil && fi.IsDir() {
				mounted = true
				if fb, tb, derr := diagnostics.DiskSpaceBytes(stagingDir); derr == nil && tb > 0 {
					const gib = 1024.0 * 1024.0 * 1024.0
					freeGB = float64(fb) / gib
					totalGB = float64(tb) / gib
					usedGB = math.Max(0, totalGB-freeGB)
					usedPct = (usedGB / totalGB) * 100.0
				}
			}
			volumes = append(volumes, driveVolumeEntry{
				ID:             "staging",
				Label:          "Staging & Unpack",
				Path:           stagingDir,
				Role:           "staging",
				MediaKind:      "staging",
				IsMain:         false,
				Mounted:        mounted,
				FreeGB:         round1(freeGB),
				TotalGB:        round1(totalGB),
				UsedGB:         round1(usedGB),
				UsedPct:        round1(usedPct),
				EstDaysToFull:  -1,
				LowSpaceAlerts: mounted && totalGB > 0 && freeGB <= diskFloorGB*1.5,
			})
		}
	}

	forecast := s.computeStorageForecast(ctx, primaryFreeGB)
	for i := range volumes {
		if volumes[i].Mounted && forecast.AvgGBPerDay >= 0.05 && volumes[i].FreeGB > 0 && volumes[i].Role != "staging" {
			d := int(math.Floor(volumes[i].FreeGB / forecast.AvgGBPerDay))
			if d >= 0 && d <= 3650 {
				volumes[i].EstDaysToFull = d
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"volumes":      volumes,
		"forecast":     forecast,
		"capabilities": caps,
	})
}

var processStartedAt = time.Now().UTC()

type activeWatcherEntry struct {
	UserID      int64   `json:"user_id"`
	Username    string  `json:"username"`
	Role        string  `json:"role"`
	Title       string  `json:"title"`
	MediaType   string  `json:"media_type"`
	Season      int     `json:"season,omitempty"`
	Episode     int     `json:"episode,omitempty"`
	PositionSec float64 `json:"position_s"`
	DurationSec float64 `json:"duration_s"`
	ProgressPct float64 `json:"progress_pct"`
	UpdatedAt   string  `json:"updated_at"`
	LiveNow     bool    `json:"live_now"`
	PlayMode    string  `json:"play_mode,omitempty"`
	MultiIP     bool    `json:"multi_ip,omitempty"`
}

// handleSystemPulse returns lightweight owner-only runtime telemetry plus active/recent watchers
// ("who is watching right now") for the Desktop Mode System Pulse & Now Watching widgets.
func (s *Server) handleSystemPulse(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	activeDL, totalBps := s.activeDownloadsSnapshot(ctx)
	liveStreams, multiIPSet := s.liveWatchSnapshot(ctx)
	liveByUser := make(map[int64]watchLiveStream, len(liveStreams))
	for _, ls := range liveStreams {
		if _, exists := liveByUser[ls.UserID]; !exists {
			liveByUser[ls.UserID] = ls
		}
	}
	recentModes := s.recentPlayModesByUser()

	watchers := make([]activeWatcherEntry, 0, 6)
	liveCount := 0
	seenUser := map[int64]bool{}
	if s.db != nil {
		now := time.Now().UTC()
		recentCutoff := now.Add(-15 * time.Minute).Format(time.RFC3339)
		liveCutoff := now.Add(-2 * time.Minute)
		rows, err := s.db.ReadMain().QueryContext(ctx, `
			SELECT wp.user_id, u.username, u.role,
			       COALESCE(t.title, '') AS title_name,
			       wp.rel_path, wp.media_type,
			       COALESCE(ep.season_number, 0), COALESCE(ep.episode_number, 0),
			       wp.position_s, wp.duration_s, wp.updated_at
			FROM watch_progress wp
			INNER JOIN users u ON u.id = wp.user_id
			LEFT JOIN titles t ON t.id = wp.title_id
			LEFT JOIN episodes ep ON ep.id = wp.episode_id
			WHERE wp.completed = 0 AND wp.position_s > 0 AND wp.updated_at >= ?
			ORDER BY wp.updated_at DESC
			LIMIT 12`, recentCutoff)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var (
					uid                int64
					uname, role        string
					titleName, relPath string
					mt, updatedAt      string
					season, epNum      int
					posSec, durSec     float64
				)
				if err := rows.Scan(&uid, &uname, &role, &titleName, &relPath, &mt, &season, &epNum, &posSec, &durSec, &updatedAt); err != nil {
					continue
				}
				if seenUser[uid] {
					continue
				}
				seenUser[uid] = true
				display := strings.TrimSpace(titleName)
				if display == "" {
					base := filepath.Base(relPath)
					display = strings.TrimSuffix(base, filepath.Ext(base))
				}
				pct := 0.0
				if durSec > 0 {
					pct = math.Min(100, math.Max(0, (posSec/durSec)*100))
				}
				live := false
				if ts, perr := time.Parse(time.RFC3339Nano, updatedAt); perr == nil && ts.After(liveCutoff) {
					live = true
				} else if ts, perr := time.Parse(time.RFC3339, updatedAt); perr == nil && ts.After(liveCutoff) {
					live = true
				}
				playMode := recentModes[uid]
				if ls, hasLive := liveByUser[uid]; hasLive {
					live = true
					if ls.PlayMode != "" {
						playMode = ls.PlayMode
					}
				}
				if live {
					liveCount++
				}
				watchers = append(watchers, activeWatcherEntry{
					UserID:      uid,
					Username:    uname,
					Role:        role,
					Title:       display,
					MediaType:   mt,
					Season:      season,
					Episode:     epNum,
					PositionSec: round1(posSec),
					DurationSec: round1(durSec),
					ProgressPct: round1(pct),
					UpdatedAt:   updatedAt,
					LiveNow:     live,
					PlayMode:    playMode,
					MultiIP:     multiIPSet[uid],
				})
			}
		}
	}
	for _, ls := range liveStreams {
		if seenUser[ls.UserID] || len(watchers) >= 12 {
			continue
		}
		seenUser[ls.UserID] = true
		liveCount++
		watchers = append(watchers, activeWatcherEntry{
			UserID:      ls.UserID,
			Username:    ls.Username,
			Role:        ls.Role,
			Title:       ls.Title,
			MediaType:   ls.MediaType,
			Season:      ls.Season,
			Episode:     ls.Episode,
			PositionSec: ls.PositionS,
			DurationSec: ls.DurationS,
			ProgressPct: ls.ProgressPct,
			UpdatedAt:   ls.UpdatedAt,
			LiveNow:     true,
			PlayMode:    ls.PlayMode,
			MultiIP:     ls.MultiIP,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"mem_alloc_mb":     round1(float64(ms.Alloc) / (1024 * 1024)),
		"mem_sys_mb":       round1(float64(ms.Sys) / (1024 * 1024)),
		"goroutines":       runtime.NumGoroutine(),
		"cpu_cores":        runtime.NumCPU(),
		"uptime_s":         int64(time.Since(processStartedAt).Seconds()),
		"active_downloads": activeDL,
		"download_bps":     totalBps,
		"live_watchers":    liveCount,
		"multi_ip_users":   len(multiIPSet),
		"active_watchers":  watchers,
		"live_transcodes":  s.liveTranscode.ListActiveSessions(),
		"transcode_load":   s.liveTranscode.Balancer().Snapshot(),
	})
}

func (s *Server) generalSettingRaw(ctx context.Context, key string) string {
	if s.db == nil {
		return ""
	}
	var raw string
	_ = s.db.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'general' AND key = ?", key,
	).Scan(&raw)
	return raw
}

func parseFloatJSON(raw string, dst *float64) (bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false, nil
	}
	var v float64
	for i, c := range raw {
		if (c < '0' || c > '9') && c != '.' && !(i == 0 && c == '-') {
			return false, nil
		}
	}
	_, err := sScanFloat(raw, &v)
	if err != nil {
		return false, err
	}
	*dst = v
	return true, nil
}

func sScanFloat(raw string, dst *float64) (int, error) {
	var v float64
	if err := jsonUnmarshalFloat(raw, &v); err != nil {
		return 0, err
	}
	*dst = v
	return 1, nil
}

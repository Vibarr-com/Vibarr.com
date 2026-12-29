package diagnostics

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	LaunchGradeReady        = "ready"
	LaunchGradeWarn         = "warn"
	LaunchGradeActionNeeded = "action_needed"

	LaunchCheckPass         = "pass"
	LaunchCheckWarn         = "warn"
	LaunchCheckActionNeeded = "action_needed"

	LaunchBackupMaxAge = 7 * 24 * time.Hour
)

// LaunchReadinessInput captures the server posture evaluated by EvaluateLaunchReadiness.
type LaunchReadinessInput struct {
	Now time.Time `json:"now,omitempty"`

	// 1. Authentication Posture
	AuthMode                string `json:"auth_mode"`
	CloudflareAccessEnabled bool   `json:"cloudflare_access_enabled"`

	// 2. Owner Two-Factor / Passkey Protection
	OwnerTOTPEnabled     bool `json:"owner_totp_enabled"`
	OwnerPasskeyCount    int  `json:"owner_passkey_count"`
	OwnerHasSecondFactor bool `json:"owner_has_second_factor"`

	// 3. Verified Database Backup Freshness + Off-Disk Encrypted Mirror
	NewestBackupAt         time.Time `json:"newest_backup_at,omitempty"`
	BackupsDir             string    `json:"backups_dir,omitempty"`
	AutoBackupEnabled      bool      `json:"auto_backup_enabled"`
	BackupMirrorConfigured bool      `json:"backup_mirror_configured"`
	LastMirrorError        string    `json:"last_mirror_error,omitempty"`

	// 4. Storage Free-Space Headroom
	DiskFloorGB         float64 `json:"disk_floor_gb"`
	LowDiskBrakeEngaged bool    `json:"low_disk_brake_engaged"`
	ConfigFreeGB        float64 `json:"config_free_gb"`
	StagingFreeGB       float64 `json:"staging_free_gb"`
	MediaFreeGB         float64 `json:"media_free_gb"`
	StagingConfigured   bool    `json:"staging_configured"`
	MediaConfigured     bool    `json:"media_configured"`
	ConfigDir           string  `json:"config_dir,omitempty"`
	StagingDir          string  `json:"staging_dir,omitempty"`
	MediaDir            string  `json:"media_dir,omitempty"`

	// 5. Torrent VPN Kill-Switch Posture
	TorrentsEnabled      bool   `json:"torrents_enabled"`
	UsenetEnabled        bool   `json:"usenet_enabled"`
	DeliveryMode         string `json:"delivery_mode,omitempty"`
	StackMode            string `json:"stack_mode,omitempty"`
	MediaScope           string `json:"media_scope,omitempty"`
	VPNKillSwitchEnabled bool   `json:"vpn_kill_switch_enabled"`
	VPNHealthy           bool   `json:"vpn_healthy"`
	VPNStatus            string `json:"vpn_status,omitempty"`

	// 6. Media Pipeline Readiness
	HasFFmpeg          bool `json:"has_ffmpeg"`
	HasFFprobe         bool `json:"has_ffprobe"`
	ProbeMediaBinaries bool `json:"probe_media_binaries,omitempty"`
	EnabledIndexers    int  `json:"enabled_indexers"`
	HealthyIndexers    int  `json:"healthy_indexers"`
	MediaRootCount     int  `json:"media_root_count"`
	HasMediaFolder     bool `json:"has_media_folder"`

	// 7. Remote Exposure Defense-in-Depth
	RemoteExposed            bool   `json:"remote_exposed"`
	BehindProxy              bool   `json:"behind_proxy"`
	HTTPSActive              bool   `json:"https_active"`
	PublicBaseURL            string `json:"public_base_url,omitempty"`
	TrustedProxiesConfigured bool   `json:"trusted_proxies_configured"`
	TrustedProxyCount        int    `json:"trusted_proxy_count"`
	UntrustedProxyDetected   bool   `json:"untrusted_proxy_detected"`
	CookieSecureMode         string `json:"cookie_secure_mode,omitempty"`
}

// LaunchReadinessCheck describes one pre-flight readiness verification item.
type LaunchReadinessCheck struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Status         string `json:"status"` // "pass" | "warn" | "action_needed"
	Points         int    `json:"points"`
	MaxPoints      int    `json:"max_points"`
	Summary        string `json:"summary"`
	Recommendation string `json:"recommendation,omitempty"`
	Action         string `json:"action,omitempty"`
	Route          string `json:"route,omitempty"`
	ActionLabel    string `json:"action_label,omitempty"`
}

// LaunchReadinessReport holds the aggregate pre-flight readiness score (0..100), grade, and 7 checks.
type LaunchReadinessReport struct {
	Score       int                    `json:"score"`
	Grade       string                 `json:"grade"` // "ready" | "warn" | "action_needed"
	Headline    string                 `json:"headline"`
	PassCount   int                    `json:"pass_count"`
	WarnCount   int                    `json:"warn_count"`
	ActionCount int                    `json:"action_count"`
	EvaluatedAt time.Time              `json:"evaluated_at"`
	Checks      []LaunchReadinessCheck `json:"checks"`
}

// EvaluateLaunchReadiness scores production server readiness (0..100) across 7 concrete security,
// resilience, storage, privacy, media pipeline, and exposure checks.
func EvaluateLaunchReadiness(in LaunchReadinessInput) LaunchReadinessReport {
	now := in.Now.UTC()
	if in.Now.IsZero() {
		now = time.Now().UTC()
	}

	checks := []LaunchReadinessCheck{
		evalAuthPosture(in),
		evalOwnerMFA(in),
		evalBackupReadiness(in, now),
		evalStorageHeadroom(in),
		evalTorrentVPNPosture(in),
		evalMediaPipelineReadiness(in),
		evalRemoteExposure(in),
	}

	score := 0
	passCount, warnCount, actionCount := 0, 0, 0
	for _, c := range checks {
		pts := c.Points
		if pts < 0 {
			pts = 0
		}
		if pts > c.MaxPoints {
			pts = c.MaxPoints
		}
		score += pts
		switch c.Status {
		case LaunchCheckPass:
			passCount++
		case LaunchCheckWarn:
			warnCount++
		default:
			actionCount++
		}
	}
	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}

	var grade, headline string
	switch {
	case actionCount > 0 || score < 60:
		grade = LaunchGradeActionNeeded
		headline = fmt.Sprintf("%d item(s) need attention before production use", max(actionCount, 1))
	case warnCount > 0 || score < 90:
		grade = LaunchGradeWarn
		headline = fmt.Sprintf("Core safeguards active — %d hardening recommendation(s) available", max(warnCount, 1))
	default:
		grade = LaunchGradeReady
		headline = "All pre-flight security, backup, storage, and pipeline checks passed"
	}

	return LaunchReadinessReport{
		Score:       score,
		Grade:       grade,
		Headline:    headline,
		PassCount:   passCount,
		WarnCount:   warnCount,
		ActionCount: actionCount,
		EvaluatedAt: now,
		Checks:      checks,
	}
}

func evalAuthPosture(in LaunchReadinessInput) LaunchReadinessCheck {
	const maxPts = 20
	mode := strings.ToLower(strings.TrimSpace(in.AuthMode))

	if in.CloudflareAccessEnabled && mode != "no_auth" {
		return LaunchReadinessCheck{
			ID:        "auth_posture",
			Name:      "Authentication Posture",
			Status:    LaunchCheckPass,
			Points:    maxPts,
			MaxPoints: maxPts,
			Summary:   "Cloudflare Access zero-trust edge authentication is active",
		}
	}

	switch mode {
	case "login":
		return LaunchReadinessCheck{
			ID:        "auth_posture",
			Name:      "Authentication Posture",
			Status:    LaunchCheckPass,
			Points:    maxPts,
			MaxPoints: maxPts,
			Summary:   "Account sign-in is enforced for every browser and device session",
		}
	case "proxy_auth":
		return LaunchReadinessCheck{
			ID:        "auth_posture",
			Name:      "Authentication Posture",
			Status:    LaunchCheckPass,
			Points:    maxPts,
			MaxPoints: maxPts,
			Summary:   "Trusted reverse-proxy identity verification is enforced",
		}
	case "local_bypass":
		return LaunchReadinessCheck{
			ID:             "auth_posture",
			Name:           "Authentication Posture",
			Status:         LaunchCheckWarn,
			Points:         10,
			MaxPoints:      maxPts,
			Summary:        "Local Network Bypass skips sign-in for direct local connections",
			Recommendation: "Switch to standard Sign-In Required or Proxy Auth so every device on your network authenticates individually.",
			Action:         "open_security",
			Route:          "system-security",
			ActionLabel:    "Configure Sign-In",
		}
	case "no_auth":
		if in.CloudflareAccessEnabled {
			return LaunchReadinessCheck{
				ID:        "auth_posture",
				Name:      "Authentication Posture",
				Status:    LaunchCheckPass,
				Points:    maxPts,
				MaxPoints: maxPts,
				Summary:   "Cloudflare Access zero-trust edge authentication is active",
			}
		}
		return LaunchReadinessCheck{
			ID:             "auth_posture",
			Name:           "Authentication Posture",
			Status:         LaunchCheckActionNeeded,
			Points:         0,
			MaxPoints:      maxPts,
			Summary:        "Authentication is disabled (No Sign-In mode)",
			Recommendation: "Enable Password / Passkey Sign-In, Proxy Auth, or Cloudflare Access immediately before exposing the server.",
			Action:         "open_security",
			Route:          "system-security",
			ActionLabel:    "Enable Sign-In",
		}
	default:
		if in.CloudflareAccessEnabled {
			return LaunchReadinessCheck{
				ID:        "auth_posture",
				Name:      "Authentication Posture",
				Status:    LaunchCheckPass,
				Points:    maxPts,
				MaxPoints: maxPts,
				Summary:   "Cloudflare Access zero-trust edge authentication is active",
			}
		}
		return LaunchReadinessCheck{
			ID:             "auth_posture",
			Name:           "Authentication Posture",
			Status:         LaunchCheckActionNeeded,
			Points:         0,
			MaxPoints:      maxPts,
			Summary:        "Authentication mode is not configured",
			Recommendation: "Enable Password / Passkey Sign-In under 2FA & Privacy.",
			Action:         "open_security",
			Route:          "system-security",
			ActionLabel:    "Configure Sign-In",
		}
	}
}

func evalOwnerMFA(in LaunchReadinessInput) LaunchReadinessCheck {
	const maxPts = 15
	hasPasskey := in.OwnerPasskeyCount > 0
	hasTOTP := in.OwnerTOTPEnabled
	if hasPasskey || hasTOTP || in.OwnerHasSecondFactor {
		var method string
		switch {
		case hasPasskey && hasTOTP:
			method = fmt.Sprintf("Owner account protected by %d passkey(s) and TOTP two-factor authentication", in.OwnerPasskeyCount)
		case hasPasskey:
			method = fmt.Sprintf("Owner account protected by %d phishing-resistant passkey(s)", in.OwnerPasskeyCount)
		case hasTOTP:
			method = "Owner account protected by TOTP authenticator two-factor verification"
		default:
			method = "Owner account second-factor protection is active"
		}
		return LaunchReadinessCheck{
			ID:        "owner_mfa",
			Name:      "Owner Two-Factor & Passkey Protection",
			Status:    LaunchCheckPass,
			Points:    maxPts,
			MaxPoints: maxPts,
			Summary:   method,
		}
	}

	mode := strings.ToLower(strings.TrimSpace(in.AuthMode))
	pts := 0
	if in.CloudflareAccessEnabled || mode == "proxy_auth" {
		pts = 5
	}
	return LaunchReadinessCheck{
		ID:             "owner_mfa",
		Name:           "Owner Two-Factor & Passkey Protection",
		Status:         LaunchCheckWarn,
		Points:         pts,
		MaxPoints:      maxPts,
		Summary:        "Owner account relies on a single factor without a passkey or TOTP authenticator",
		Recommendation: "Register a hardware/device Passkey or enable 2FA TOTP to protect administrative actions.",
		Action:         "open_security",
		Route:          "system-security",
		ActionLabel:    "Enable 2FA / Passkey",
	}
}

func evalBackupReadiness(in LaunchReadinessInput, now time.Time) LaunchReadinessCheck {
	const maxPts = 15
	newest := in.NewestBackupAt.UTC()
	if newest.IsZero() && strings.TrimSpace(in.BackupsDir) != "" {
		newest = newestVerifiedBackupTime(in.BackupsDir)
	}

	if newest.IsZero() {
		return LaunchReadinessCheck{
			ID:             "backup_freshness",
			Name:           "Verified Backup & Off-Disk Mirror",
			Status:         LaunchCheckActionNeeded,
			Points:         0,
			MaxPoints:      maxPts,
			Summary:        "No verified database backup exists yet",
			Recommendation: "Create a verified database snapshot now, ensure scheduled backups stay enabled, and store an encrypted archive off-disk.",
			Action:         "open_backups",
			Route:          "system-backups",
			ActionLabel:    "Open Backups",
		}
	}

	age := now.Sub(newest)
	if age < 0 {
		age = 0
	}
	days := int(age.Hours() / 24)
	if age > LaunchBackupMaxAge {
		return LaunchReadinessCheck{
			ID:             "backup_freshness",
			Name:           "Verified Backup & Off-Disk Mirror",
			Status:         LaunchCheckActionNeeded,
			Points:         0,
			MaxPoints:      maxPts,
			Summary:        fmt.Sprintf("Latest verified backup is %d days old (older than the 7-day target)", days),
			Recommendation: "Run a fresh verified backup and verify that automatic scheduled backups are enabled.",
			Action:         "open_backups",
			Route:          "system-backups",
			ActionLabel:    "Run Backup",
		}
	}

	ageText := "less than 24h old"
	if days == 1 {
		ageText = "1 day old"
	} else if days > 1 {
		ageText = fmt.Sprintf("%d days old", days)
	}

	if !in.BackupMirrorConfigured {
		return LaunchReadinessCheck{
			ID:             "backup_freshness",
			Name:           "Verified Backup & Off-Disk Mirror",
			Status:         LaunchCheckWarn,
			Points:         10,
			MaxPoints:      maxPts,
			Summary:        fmt.Sprintf("Verified database backup is fresh (%s), stored only on the primary disk", ageText),
			Recommendation: "Export or mirror encrypted backup archives to a separate drive or NAS share so single-disk loss cannot erase your database.",
			Action:         "open_backups",
			Route:          "system-backups",
			ActionLabel:    "Configure Off-Disk Backup",
		}
	}

	if errMsg := strings.TrimSpace(in.LastMirrorError); errMsg != "" {
		return LaunchReadinessCheck{
			ID:             "backup_freshness",
			Name:           "Verified Backup & Off-Disk Mirror",
			Status:         LaunchCheckWarn,
			Points:         8,
			MaxPoints:      maxPts,
			Summary:        fmt.Sprintf("Local backup is fresh (%s), but off-disk encrypted mirror reported an issue", ageText),
			Recommendation: "Check the off-disk backup destination mount and passphrase settings.",
			Action:         "open_backups",
			Route:          "system-backups",
			ActionLabel:    "Inspect Mirror",
		}
	}

	return LaunchReadinessCheck{
		ID:        "backup_freshness",
		Name:      "Verified Backup & Off-Disk Mirror",
		Status:    LaunchCheckPass,
		Points:    maxPts,
		MaxPoints: maxPts,
		Summary:   fmt.Sprintf("Verified database backup is fresh (%s) with off-disk encrypted mirror active", ageText),
	}
}

func newestVerifiedBackupTime(backupsDir string) time.Time {
	entries, err := os.ReadDir(strings.TrimSpace(backupsDir))
	if err != nil {
		return time.Time{}
	}
	var newest time.Time
	for _, e := range entries {
		name := e.Name()
		low := strings.ToLower(name)
		if e.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		if !strings.HasSuffix(low, ".db") && !strings.HasSuffix(low, ".vbrbak") {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil || info.Size() <= 0 {
			continue
		}
		mt := info.ModTime().UTC()
		if newest.IsZero() || mt.After(newest) {
			newest = mt
		}
	}
	return newest
}

func evalStorageHeadroom(in LaunchReadinessInput) LaunchReadinessCheck {
	const maxPts = 15
	floor := in.DiskFloorGB
	if floor <= 0 {
		floor = 10.0
	}

	type volReading struct {
		label string
		free  float64
	}
	var readings []volReading

	cfgFree := in.ConfigFreeGB
	if cfgFree <= 0 && strings.TrimSpace(in.ConfigDir) != "" {
		if probed, err := probeFreeSpace(in.ConfigDir, false, ""); err == nil {
			cfgFree = probed
		}
	}
	readings = append(readings, volReading{label: "Config", free: cfgFree})

	stgFree := in.StagingFreeGB
	if stgFree <= 0 && strings.TrimSpace(in.StagingDir) != "" {
		if probed, err := probeFreeSpace(in.StagingDir, true, "staging unavailable"); err == nil {
			stgFree = probed
		}
	}
	if in.StagingConfigured || in.StagingFreeGB > 0 || stgFree > 0 {
		readings = append(readings, volReading{label: "Staging", free: stgFree})
	}

	medFree := in.MediaFreeGB
	if medFree <= 0 && strings.TrimSpace(in.MediaDir) != "" {
		if probed, err := probeFreeSpace(in.MediaDir, true, "media unavailable"); err == nil {
			medFree = probed
		}
	}
	if in.MediaConfigured || in.MediaFreeGB > 0 || medFree > 0 {
		readings = append(readings, volReading{label: "Media", free: medFree})
	}

	lowest := readings[0]
	for _, r := range readings[1:] {
		if r.free < lowest.free {
			lowest = r
		}
	}

	if in.LowDiskBrakeEngaged || lowest.free < floor {
		return LaunchReadinessCheck{
			ID:             "storage_headroom",
			Name:           "Storage Free-Space Headroom",
			Status:         LaunchCheckActionNeeded,
			Points:         0,
			MaxPoints:      maxPts,
			Summary:        fmt.Sprintf("%s volume has %.1f GB free — below %.1f GB Low-Disk Safety Brake floor", lowest.label, lowest.free, floor),
			Recommendation: "Free up space or expand storage volumes so SQLite databases and media imports never run out of disk.",
			Action:         "open_roots",
			Route:          "config-folders",
			ActionLabel:    "Manage Folders",
		}
	}

	comfortFloor := floor * 1.5
	if lowest.free < comfortFloor {
		return LaunchReadinessCheck{
			ID:             "storage_headroom",
			Name:           "Storage Free-Space Headroom",
			Status:         LaunchCheckWarn,
			Points:         10,
			MaxPoints:      maxPts,
			Summary:        fmt.Sprintf("%s volume has %.1f GB free — above %.1f GB safety floor, but headroom is tight", lowest.label, lowest.free, floor),
			Recommendation: "Review Storage Cleanup rules or expand capacity before automated grabs engage the Low-Disk Safety Brake.",
			Action:         "open_cleanup",
			Route:          "guard-storage",
			ActionLabel:    "Storage Cleanup",
		}
	}

	return LaunchReadinessCheck{
		ID:        "storage_headroom",
		Name:      "Storage Free-Space Headroom",
		Status:    LaunchCheckPass,
		Points:    maxPts,
		MaxPoints: maxPts,
		Summary:   fmt.Sprintf("All checked volumes have healthy headroom (lowest: %s at %.1f GB free vs %.1f GB floor)", lowest.label, lowest.free, floor),
	}
}

func evalTorrentVPNPosture(in LaunchReadinessInput) LaunchReadinessCheck {
	const maxPts = 10
	stack := strings.ToLower(strings.TrimSpace(in.StackMode))
	scope := strings.ToLower(strings.TrimSpace(in.MediaScope))

	// The delivery mode is no exception: on-demand play fetches torrent sources from peers too.
	if !in.TorrentsEnabled || stack == "apps_only" || scope == "none" {
		reason := "Torrent downloads are turned off in the current workspace mode"
		if stack == "apps_only" || scope == "none" {
			reason = "Built-in BitTorrent client is inactive in the current workspace mode"
		}
		return LaunchReadinessCheck{
			ID:        "torrent_vpn_posture",
			Name:      "Torrent VPN Kill-Switch Posture",
			Status:    LaunchCheckPass,
			Points:    maxPts,
			MaxPoints: maxPts,
			Summary:   reason,
		}
	}

	if !in.VPNKillSwitchEnabled {
		return LaunchReadinessCheck{
			ID:             "torrent_vpn_posture",
			Name:           "Torrent VPN Kill-Switch Posture",
			Status:         LaunchCheckWarn,
			Points:         3,
			MaxPoints:      maxPts,
			Summary:        "Torrents are enabled without the VPN kill-switch",
			Recommendation: "Enable the VPN kill-switch under Downloads → VPN so peer swarm traffic never egresses over your direct IP.",
			Action:         "open_vpn",
			Route:          "media-queue?tab=settings&sub=vpn",
			ActionLabel:    "Configure VPN",
		}
	}

	if !in.VPNHealthy {
		status := strings.TrimSpace(in.VPNStatus)
		if status == "" {
			status = "disconnected"
		}
		return LaunchReadinessCheck{
			ID:             "torrent_vpn_posture",
			Name:           "Torrent VPN Kill-Switch Posture",
			Status:         LaunchCheckActionNeeded,
			Points:         0,
			MaxPoints:      maxPts,
			Summary:        fmt.Sprintf("VPN kill-switch is active while tunnel is %s — torrent downloads are halted", status),
			Recommendation: "Reconnect or repair the VPN tunnel configuration so protected torrent traffic can resume.",
			Action:         "open_vpn",
			Route:          "media-queue?tab=settings&sub=vpn",
			ActionLabel:    "Repair VPN",
		}
	}

	return LaunchReadinessCheck{
		ID:        "torrent_vpn_posture",
		Name:      "Torrent VPN Kill-Switch Posture",
		Status:    LaunchCheckPass,
		Points:    maxPts,
		MaxPoints: maxPts,
		Summary:   "VPN kill-switch is enforced and the tunnel is connected",
	}
}

func evalMediaPipelineReadiness(in LaunchReadinessInput) LaunchReadinessCheck {
	const maxPts = 15
	hasFFmpeg := in.HasFFmpeg
	hasFFprobe := in.HasFFprobe
	if in.ProbeMediaBinaries && !hasFFmpeg && !hasFFprobe {
		_, errFF := exec.LookPath("ffmpeg")
		_, errFP := exec.LookPath("ffprobe")
		hasFFmpeg = errFF == nil
		hasFFprobe = errFP == nil
	}

	hasMediaFolder := in.HasMediaFolder || in.MediaRootCount > 0 || strings.TrimSpace(in.MediaDir) != ""
	hasIndexer := in.HealthyIndexers > 0 || in.EnabledIndexers > 0
	hasSource := hasMediaFolder || hasIndexer
	hasBothBins := hasFFmpeg && hasFFprobe

	if !hasSource && !hasBothBins {
		return LaunchReadinessCheck{
			ID:             "media_pipeline",
			Name:           "Media Pipeline Readiness",
			Status:         LaunchCheckActionNeeded,
			Points:         0,
			MaxPoints:      maxPts,
			Summary:        "Missing ffmpeg/ffprobe binaries and no indexer or media folder configured",
			Recommendation: "Install ffmpeg + ffprobe (or run the official container) and configure at least one media folder or indexer.",
			Action:         "open_roots",
			Route:          "config-folders",
			ActionLabel:    "Configure Media Folders",
		}
	}

	if !hasSource {
		return LaunchReadinessCheck{
			ID:             "media_pipeline",
			Name:           "Media Pipeline Readiness",
			Status:         LaunchCheckActionNeeded,
			Points:         5,
			MaxPoints:      maxPts,
			Summary:        "FFmpeg & FFprobe are ready, but no indexer or media library folder is configured yet",
			Recommendation: "Add at least one media library folder or connect an indexer to begin watching and automating.",
			Action:         "open_indexers",
			Route:          "config-indexers",
			ActionLabel:    "Add Indexer or Folder",
		}
	}

	if !hasBothBins {
		missing := "ffmpeg and ffprobe"
		pts := 5
		if hasFFmpeg && !hasFFprobe {
			missing = "ffprobe"
			pts = 8
		} else if !hasFFmpeg && hasFFprobe {
			missing = "ffmpeg"
			pts = 8
		}
		return LaunchReadinessCheck{
			ID:             "media_pipeline",
			Name:           "Media Pipeline Readiness",
			Status:         LaunchCheckWarn,
			Points:         pts,
			MaxPoints:      maxPts,
			Summary:        fmt.Sprintf("Library source is configured, but %s is missing on PATH", missing),
			Recommendation: "Install ffmpeg and ffprobe so stream inspection, subtitle extraction, and live transcoding work for all formats.",
			Action:         "open_convert",
			Route:          "convert-queue",
			ActionLabel:    "Open Media Convert",
		}
	}

	if in.EnabledIndexers > 0 && in.HealthyIndexers <= 0 {
		return LaunchReadinessCheck{
			ID:             "media_pipeline",
			Name:           "Media Pipeline Readiness",
			Status:         LaunchCheckWarn,
			Points:         10,
			MaxPoints:      maxPts,
			Summary:        fmt.Sprintf("FFmpeg & FFprobe ready, but all %d enabled indexer(s) are in cooldown", in.EnabledIndexers),
			Recommendation: "Test your indexers and verify API keys or rate-limit cooldowns.",
			Action:         "open_indexers",
			Route:          "config-indexers",
			ActionLabel:    "Check Indexers",
		}
	}

	return LaunchReadinessCheck{
		ID:        "media_pipeline",
		Name:      "Media Pipeline Readiness",
		Status:    LaunchCheckPass,
		Points:    maxPts,
		MaxPoints: maxPts,
		Summary:   "FFmpeg & FFprobe verified with active media library / indexer pipeline",
	}
}

func evalRemoteExposure(in LaunchReadinessInput) LaunchReadinessCheck {
	const maxPts = 10
	base := strings.ToLower(strings.TrimSpace(in.PublicBaseURL))
	httpsBase := strings.HasPrefix(base, "https://")
	httpBase := strings.HasPrefix(base, "http://")
	isHTTPS := in.HTTPSActive || in.CloudflareAccessEnabled || httpsBase
	hasTrustedProxies := in.TrustedProxiesConfigured || in.TrustedProxyCount > 0 || in.CloudflareAccessEnabled
	cookieMode := strings.ToLower(strings.TrimSpace(in.CookieSecureMode))

	if in.UntrustedProxyDetected {
		return LaunchReadinessCheck{
			ID:             "remote_exposure",
			Name:           "Remote Exposure Defense-in-Depth",
			Status:         LaunchCheckActionNeeded,
			Points:         0,
			MaxPoints:      maxPts,
			Summary:        "A reverse proxy is passing requests to Vibarr, but it is not listed in Trusted Proxies",
			Recommendation: "Open General settings and add the address of your reverse proxy to Trusted Proxies. Until then Vibarr cannot tell visitors apart, so login limits and HTTPS detection are wrong.",
			Action:         "open_general",
			Route:          "system-general",
			ActionLabel:    "Configure Trusted Proxies",
		}
	}

	if (in.RemoteExposed || httpBase) && !isHTTPS {
		return LaunchReadinessCheck{
			ID:             "remote_exposure",
			Name:           "Remote Exposure Defense-in-Depth",
			Status:         LaunchCheckActionNeeded,
			Points:         0,
			MaxPoints:      maxPts,
			Summary:        "Remote access is configured over plain HTTP without TLS/HTTPS encryption",
			Recommendation: "Serve external traffic strictly over HTTPS via a TLS reverse proxy or Cloudflare Tunnel.",
			Action:         "open_general",
			Route:          "system-general",
			ActionLabel:    "Fix Remote HTTPS",
		}
	}

	if cookieMode == "off" && (in.RemoteExposed || in.BehindProxy || isHTTPS) {
		return LaunchReadinessCheck{
			ID:             "remote_exposure",
			Name:           "Remote Exposure Defense-in-Depth",
			Status:         LaunchCheckWarn,
			Points:         4,
			MaxPoints:      maxPts,
			Summary:        "Secure session cookie flag is explicitly turned off on a proxied/HTTPS setup",
			Recommendation: "Set Cookie Secure Mode to Auto or Always so session cookies cannot travel over plain HTTP.",
			Action:         "open_general",
			Route:          "system-general",
			ActionLabel:    "Harden Cookies",
		}
	}

	if (in.BehindProxy || in.RemoteExposed || httpsBase) && !hasTrustedProxies {
		return LaunchReadinessCheck{
			ID:             "remote_exposure",
			Name:           "Remote Exposure Defense-in-Depth",
			Status:         LaunchCheckWarn,
			Points:         6,
			MaxPoints:      maxPts,
			Summary:        "Vibarr is reached through a reverse proxy, but Trusted Proxies is empty",
			Recommendation: "Open General settings and add the address of your reverse proxy to Trusted Proxies, so login limits and remote-stream detection see each visitor's own address.",
			Action:         "open_general",
			Route:          "system-general",
			ActionLabel:    "Configure Trusted Proxies",
		}
	}

	if isHTTPS {
		return LaunchReadinessCheck{
			ID:        "remote_exposure",
			Name:      "Remote Exposure Defense-in-Depth",
			Status:    LaunchCheckPass,
			Points:    maxPts,
			MaxPoints: maxPts,
			Summary:   "HTTPS transport and trusted proxy boundaries are properly configured",
		}
	}

	return LaunchReadinessCheck{
		ID:        "remote_exposure",
		Name:      "Remote Exposure Defense-in-Depth",
		Status:    LaunchCheckPass,
		Points:    maxPts,
		MaxPoints: maxPts,
		Summary:   "Direct local-only binding with no unencrypted remote exposure detected",
	}
}

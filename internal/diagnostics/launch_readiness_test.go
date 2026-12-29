package diagnostics_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/diagnostics"
)

func fullyReadyInput(now time.Time) diagnostics.LaunchReadinessInput {
	return diagnostics.LaunchReadinessInput{
		Now:                      now,
		AuthMode:                 "login",
		OwnerTOTPEnabled:         true,
		OwnerPasskeyCount:        1,
		NewestBackupAt:           now.Add(-12 * time.Hour),
		AutoBackupEnabled:        true,
		BackupMirrorConfigured:   true,
		DiskFloorGB:              10.0,
		ConfigFreeGB:             48.0,
		StagingConfigured:        true,
		StagingFreeGB:            120.0,
		MediaConfigured:          true,
		MediaFreeGB:              800.0,
		UsenetEnabled:            true,
		TorrentsEnabled:          false,
		HasFFmpeg:                true,
		HasFFprobe:               true,
		EnabledIndexers:          2,
		HealthyIndexers:          2,
		MediaRootCount:           1,
		RemoteExposed:            true,
		BehindProxy:              true,
		HTTPSActive:              true,
		TrustedProxiesConfigured: true,
		CookieSecureMode:         "auto",
	}
}

func findLaunchCheck(t *testing.T, rep diagnostics.LaunchReadinessReport, id string) diagnostics.LaunchReadinessCheck {
	t.Helper()
	for _, c := range rep.Checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("missing check %q in report %+v", id, rep.Checks)
	return diagnostics.LaunchReadinessCheck{}
}

func TestEvaluateLaunchReadinessAllPassing(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	rep := diagnostics.EvaluateLaunchReadiness(fullyReadyInput(now))

	if rep.Score != 100 {
		t.Fatalf("score = %d, want 100 (%+v)", rep.Score, rep.Checks)
	}
	if rep.Grade != diagnostics.LaunchGradeReady {
		t.Fatalf("grade = %q, want %q", rep.Grade, diagnostics.LaunchGradeReady)
	}
	if len(rep.Checks) != 7 || rep.PassCount != 7 || rep.WarnCount != 0 || rep.ActionCount != 0 {
		t.Fatalf("counts = len=%d pass=%d warn=%d action=%d, want 7/7/0/0",
			len(rep.Checks), rep.PassCount, rep.WarnCount, rep.ActionCount)
	}
}

func TestEvaluateLaunchReadinessAuthPostureAndMFA(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	// no_auth triggers action_needed on auth_posture and drops report grade to action_needed.
	in := fullyReadyInput(now)
	in.AuthMode = "no_auth"
	rep := diagnostics.EvaluateLaunchReadiness(in)
	authChk := findLaunchCheck(t, rep, "auth_posture")
	if authChk.Status != diagnostics.LaunchCheckActionNeeded || authChk.Route != "system-security" {
		t.Fatalf("no_auth check = %+v, want action_needed + system-security", authChk)
	}
	if rep.Grade != diagnostics.LaunchGradeActionNeeded {
		t.Fatalf("no_auth grade = %q, want action_needed", rep.Grade)
	}

	// local_bypass triggers warn on auth_posture.
	in = fullyReadyInput(now)
	in.AuthMode = "local_bypass"
	rep = diagnostics.EvaluateLaunchReadiness(in)
	authChk = findLaunchCheck(t, rep, "auth_posture")
	if authChk.Status != diagnostics.LaunchCheckWarn {
		t.Fatalf("local_bypass check = %+v, want warn", authChk)
	}
	if rep.Grade != diagnostics.LaunchGradeWarn {
		t.Fatalf("local_bypass grade = %q, want warn", rep.Grade)
	}

	// proxy_auth and Cloudflare Access both pass auth_posture.
	for _, tc := range []struct {
		name string
		mode string
		cf   bool
	}{
		{"proxy_auth", "proxy_auth", false},
		{"cloudflare_access", "local_bypass", true},
	} {
		in = fullyReadyInput(now)
		in.AuthMode = tc.mode
		in.CloudflareAccessEnabled = tc.cf
		rep = diagnostics.EvaluateLaunchReadiness(in)
		if c := findLaunchCheck(t, rep, "auth_posture"); c.Status != diagnostics.LaunchCheckPass {
			t.Fatalf("%s auth_posture = %+v, want pass", tc.name, c)
		}
	}

	// Missing owner 2FA and passkey warns with route to system-security.
	in = fullyReadyInput(now)
	in.OwnerTOTPEnabled = false
	in.OwnerPasskeyCount = 0
	rep = diagnostics.EvaluateLaunchReadiness(in)
	mfaChk := findLaunchCheck(t, rep, "owner_mfa")
	if mfaChk.Status != diagnostics.LaunchCheckWarn || mfaChk.Route != "system-security" {
		t.Fatalf("missing mfa = %+v, want warn + system-security", mfaChk)
	}
}

func TestEvaluateLaunchReadinessBackupAndMirror(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	// Missing backup -> action_needed.
	in := fullyReadyInput(now)
	in.NewestBackupAt = time.Time{}
	rep := diagnostics.EvaluateLaunchReadiness(in)
	bChk := findLaunchCheck(t, rep, "backup_freshness")
	if bChk.Status != diagnostics.LaunchCheckActionNeeded || bChk.Route != "system-backups" {
		t.Fatalf("missing backup = %+v, want action_needed + system-backups", bChk)
	}

	// Stale backup (> 7 days) -> action_needed.
	in = fullyReadyInput(now)
	in.NewestBackupAt = now.Add(-9 * 24 * time.Hour)
	rep = diagnostics.EvaluateLaunchReadiness(in)
	if c := findLaunchCheck(t, rep, "backup_freshness"); c.Status != diagnostics.LaunchCheckActionNeeded {
		t.Fatalf("stale backup = %+v, want action_needed", c)
	}

	// Fresh backup on disk without off-disk mirror -> warn recommending encrypted mirror.
	dir := t.TempDir()
	dbSnap := filepath.Join(dir, "vibarr-verified.db")
	if err := os.WriteFile(dbSnap, []byte("sqlite-verified"), 0o600); err != nil {
		t.Fatal(err)
	}
	freshTime := now.Add(-2 * 24 * time.Hour)
	if err := os.Chtimes(dbSnap, freshTime, freshTime); err != nil {
		t.Fatal(err)
	}
	in = fullyReadyInput(now)
	in.NewestBackupAt = time.Time{}
	in.BackupsDir = dir
	in.BackupMirrorConfigured = false
	rep = diagnostics.EvaluateLaunchReadiness(in)
	bChk = findLaunchCheck(t, rep, "backup_freshness")
	if bChk.Status != diagnostics.LaunchCheckWarn || bChk.Points != 10 {
		t.Fatalf("fresh backup without mirror = %+v, want warn with 10 pts", bChk)
	}
}

func TestEvaluateLaunchReadinessStorageAndTorrentVPN(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	// Staging below disk floor -> action_needed.
	in := fullyReadyInput(now)
	in.StagingFreeGB = 6.5
	in.DiskFloorGB = 10.0
	rep := diagnostics.EvaluateLaunchReadiness(in)
	stChk := findLaunchCheck(t, rep, "storage_headroom")
	if stChk.Status != diagnostics.LaunchCheckActionNeeded || stChk.Route != "config-folders" {
		t.Fatalf("low staging disk = %+v, want action_needed + config-folders", stChk)
	}

	// Tight headroom (between 1.0x and 1.5x floor) -> warn.
	in = fullyReadyInput(now)
	in.MediaFreeGB = 12.0
	in.DiskFloorGB = 10.0
	rep = diagnostics.EvaluateLaunchReadiness(in)
	if c := findLaunchCheck(t, rep, "storage_headroom"); c.Status != diagnostics.LaunchCheckWarn || c.Route != "guard-storage" {
		t.Fatalf("tight headroom = %+v, want warn + guard-storage", c)
	}

	// On-demand play runs a torrent engine on this machine, so it is judged on the kill-switch too.
	for _, mode := range []string{"ondemand", "stream_only"} {
		in = fullyReadyInput(now)
		in.TorrentsEnabled = true
		in.DeliveryMode = mode
		in.VPNKillSwitchEnabled = false
		rep = diagnostics.EvaluateLaunchReadiness(in)
		if c := findLaunchCheck(t, rep, "torrent_vpn_posture"); c.Status != diagnostics.LaunchCheckWarn {
			t.Fatalf("%s without kill-switch = %+v, want warn", mode, c)
		}
	}

	// Torrents enabled without kill-switch -> warn.
	in = fullyReadyInput(now)
	in.TorrentsEnabled = true
	in.DeliveryMode = "both"
	in.VPNKillSwitchEnabled = false
	rep = diagnostics.EvaluateLaunchReadiness(in)
	vpnChk := findLaunchCheck(t, rep, "torrent_vpn_posture")
	if vpnChk.Status != diagnostics.LaunchCheckWarn || vpnChk.Route != "media-queue?tab=settings&sub=vpn" {
		t.Fatalf("torrents without kill-switch = %+v, want warn + vpn route", vpnChk)
	}

	// Torrents enabled + kill-switch enabled + unhealthy tunnel -> action_needed.
	in.VPNKillSwitchEnabled = true
	in.VPNHealthy = false
	in.VPNStatus = "down"
	rep = diagnostics.EvaluateLaunchReadiness(in)
	if c := findLaunchCheck(t, rep, "torrent_vpn_posture"); c.Status != diagnostics.LaunchCheckActionNeeded {
		t.Fatalf("unhealthy vpn tunnel = %+v, want action_needed", c)
	}

	// Torrents enabled + kill-switch enabled + healthy tunnel -> pass.
	in.VPNHealthy = true
	rep = diagnostics.EvaluateLaunchReadiness(in)
	if c := findLaunchCheck(t, rep, "torrent_vpn_posture"); c.Status != diagnostics.LaunchCheckPass {
		t.Fatalf("healthy vpn tunnel = %+v, want pass", c)
	}
}

func TestEvaluateLaunchReadinessPipelineAndRemoteExposure(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	// Missing ffprobe warns on media pipeline.
	in := fullyReadyInput(now)
	in.HasFFprobe = false
	rep := diagnostics.EvaluateLaunchReadiness(in)
	mpChk := findLaunchCheck(t, rep, "media_pipeline")
	if mpChk.Status != diagnostics.LaunchCheckWarn || mpChk.Route != "convert-queue" {
		t.Fatalf("missing ffprobe = %+v, want warn + convert-queue", mpChk)
	}

	// No indexers and no media roots -> action_needed.
	in = fullyReadyInput(now)
	in.EnabledIndexers = 0
	in.HealthyIndexers = 0
	in.MediaRootCount = 0
	in.HasMediaFolder = false
	in.MediaDir = ""
	rep = diagnostics.EvaluateLaunchReadiness(in)
	if c := findLaunchCheck(t, rep, "media_pipeline"); c.Status != diagnostics.LaunchCheckActionNeeded {
		t.Fatalf("no source pipeline = %+v, want action_needed", c)
	}

	// Remote HTTP exposure without HTTPS -> action_needed.
	in = fullyReadyInput(now)
	in.RemoteExposed = true
	in.HTTPSActive = false
	in.PublicBaseURL = "http://media.example.com"
	rep = diagnostics.EvaluateLaunchReadiness(in)
	exChk := findLaunchCheck(t, rep, "remote_exposure")
	if exChk.Status != diagnostics.LaunchCheckActionNeeded || exChk.Route != "system-general" {
		t.Fatalf("plain http exposure = %+v, want action_needed + system-general", exChk)
	}

	// Untrusted proxy detected -> action_needed.
	in = fullyReadyInput(now)
	in.UntrustedProxyDetected = true
	rep = diagnostics.EvaluateLaunchReadiness(in)
	if c := findLaunchCheck(t, rep, "remote_exposure"); c.Status != diagnostics.LaunchCheckActionNeeded {
		t.Fatalf("untrusted proxy = %+v, want action_needed", c)
	}

	// Behind proxy with HTTPS but no trusted proxies configured -> warn.
	in = fullyReadyInput(now)
	in.TrustedProxiesConfigured = false
	in.TrustedProxyCount = 0
	rep = diagnostics.EvaluateLaunchReadiness(in)
	if c := findLaunchCheck(t, rep, "remote_exposure"); c.Status != diagnostics.LaunchCheckWarn {
		t.Fatalf("missing trusted proxies = %+v, want warn", c)
	}
}

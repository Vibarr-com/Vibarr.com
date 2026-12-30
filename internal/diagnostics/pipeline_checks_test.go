package diagnostics_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
)

func findCheck(t *testing.T, checks []diagnostics.CheckResult, name string) diagnostics.CheckResult {
	t.Helper()
	for _, c := range checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("missing check %q in %+v", name, checks)
	return diagnostics.CheckResult{}
}

func TestPipelineChecksIndexersAndDownloaders(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	// 1. 0 enabled indexers and 0 ready downloaders in standard workspace -> both warn with actions.
	checks := diagnostics.BuildPipelineChecks(ctx, dbm, diagnostics.PipelineOptions{
		MediaScope:      "both",
		StackMode:       "vibarr",
		UsenetEnabled:   true,
		TorrentsEnabled: false,
		ReadyUsenet:     0,
		EnabledIndexers: 0,
		HealthyIndexers: 0,
		IndexersCounted: true,
		BackupsDir:      filepath.Join(dir, "backups"),
		Now:             now,
	})
	ix := findCheck(t, checks, "Indexers Readiness")
	if ix.Status != "warn" || ix.Action != "open_indexers" {
		t.Fatalf("0 indexers: got %+v, want warn + open_indexers", ix)
	}
	dl := findCheck(t, checks, "Downloader Readiness")
	if dl.Status != "warn" || dl.Action != "open_clients" {
		t.Fatalf("0 ready downloaders: got %+v, want warn + open_clients", dl)
	}

	// 2. All enabled indexers in active circuit-breaker cooldown (verified directly from SQLite).
	futureCooldown := now.Add(30 * time.Minute).Format(time.RFC3339Nano)
	if _, err := dbm.Main.ExecContext(ctx,
		`INSERT INTO indexers (name, protocol, base_url, api_key, enabled, auto_hunt, health_status, consecutive_failures, cooldown_until, created_at, updated_at)
		 VALUES ('Primary Feed', 'newznab', 'https://indexer.example/api', 'k', 1, 1, 'cooldown', 4, ?, ?, ?)`,
		futureCooldown, now.Format(time.RFC3339), now.Format(time.RFC3339),
	); err != nil {
		t.Fatal(err)
	}
	checks = diagnostics.BuildPipelineChecks(ctx, dbm, diagnostics.PipelineOptions{
		MediaScope:    "movies",
		StackMode:     "vibarr",
		UsenetEnabled: true,
		ReadyUsenet:   1,
		BackupsDir:    filepath.Join(dir, "backups"),
		Now:           now,
	})
	ix = findCheck(t, checks, "Indexers Readiness")
	if ix.Status != "error" || ix.Action != "open_indexers" || !strings.Contains(ix.Detail, "cooldown") {
		t.Fatalf("all indexers in cooldown: got %+v, want error + open_indexers", ix)
	}
	dl = findCheck(t, checks, "Downloader Readiness")
	if dl.Status != "ok" || dl.Action != "" {
		t.Fatalf("1 ready downloader: got %+v, want ok", dl)
	}

	// 3. media_scope=none and stack_mode=apps_only suppress indexer/downloader warnings.
	for _, tc := range []struct {
		scope string
		stack string
	}{
		{"none", "vibarr"},
		{"both", "apps_only"},
	} {
		sub := diagnostics.BuildPipelineChecks(ctx, dbm, diagnostics.PipelineOptions{
			MediaScope:      tc.scope,
			StackMode:       tc.stack,
			UsenetEnabled:   true,
			ReadyUsenet:     0,
			EnabledIndexers: 0,
			HealthyIndexers: 0,
			IndexersCounted: true,
			Now:             now,
		})
		if c := findCheck(t, sub, "Indexers Readiness"); c.Status != "ok" {
			t.Fatalf("scope=%s stack=%s indexers: got %+v, want ok", tc.scope, tc.stack, c)
		}
		if c := findCheck(t, sub, "Downloader Readiness"); c.Status != "ok" {
			t.Fatalf("scope=%s stack=%s downloaders: got %+v, want ok", tc.scope, tc.stack, c)
		}
	}
}

func TestPipelineChecksVPNGuardBackupsAndStuckDownloads(t *testing.T) {
	dir := t.TempDir()
	backupsDir := filepath.Join(dir, "backups")
	if err := os.MkdirAll(backupsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	// 1. Torrents enabled WITHOUT kill-switch -> ok (no nag), missing backup -> warn (open_backups).
	checks := diagnostics.BuildPipelineChecks(ctx, dbm, diagnostics.PipelineOptions{
		MediaScope:           "both",
		StackMode:            "vibarr",
		TorrentsEnabled:      true,
		ReadyTorrent:         1,
		EnabledIndexers:      1,
		HealthyIndexers:      1,
		IndexersCounted:      true,
		VPNKillSwitchEnabled: false,
		VPNHealthy:           false,
		BackupsDir:           backupsDir,
		Now:                  now,
	})
	if vpn := findCheck(t, checks, "Torrent VPN Guard"); vpn.Status != "ok" || vpn.Action != "" {
		t.Fatalf("torrents without kill-switch must not nag: got %+v", vpn)
	}
	if bk := findCheck(t, checks, "Backup Freshness"); bk.Status != "warn" || bk.Action != "open_backups" {
		t.Fatalf("missing backup: got %+v, want warn + open_backups", bk)
	}

	// 2. Kill-switch enabled while VPN tunnel is unhealthy -> error (open_vpn).
	// Stale backup (>7 days) -> warn (open_backups).
	backupFile := filepath.Join(backupsDir, "vibarr_auto_test.db")
	if err := os.WriteFile(backupFile, []byte("sqlite-backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	tenDaysAgo := now.Add(-10 * 24 * time.Hour)
	if err := os.Chtimes(backupFile, tenDaysAgo, tenDaysAgo); err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.ExecContext(ctx,
		`INSERT INTO schedules (task, enabled, preset, last_run_at, last_status, last_error, last_summary, next_run_at, created_at, updated_at)
		 VALUES ('verified_backup', 1, 'daily', ?, 'ok', '', 'ok', ?, ?, ?)`,
		tenDaysAgo.Format(time.RFC3339), now.Add(12*time.Hour).Format(time.RFC3339), tenDaysAgo.Format(time.RFC3339), tenDaysAgo.Format(time.RFC3339),
	); err != nil {
		t.Fatal(err)
	}

	// Seed stuck (>24h) failed, completed, and unpacked downloads plus a recent one (<24h), an aged failed one (>7d), and an imported one (>24h).
	old30h := now.Add(-30 * time.Hour).Format(time.RFC3339Nano)
	aged14d := now.Add(-14 * 24 * time.Hour).Format(time.RFC3339Nano)
	recent2h := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
	for _, row := range []struct {
		title string
		state string
		ts    string
	}{
		{"Charade.1963.1080p.Failed", "failed", old30h},
		{"Old.Historical.Failed.1080p", "failed", aged14d},
		{"His.Girl.Friday.1940.Completed", "completed", old30h},
		{"Sherlock.Jr.1924.Unpacked", "unpacked", old30h},
		{"Recent.Failure.1080p", "failed", recent2h},
		{"Already.Imported.1080p", "imported", old30h},
	} {
		if _, err := dbm.Main.ExecContext(ctx,
			`INSERT INTO downloads (release_title, protocol, state, created_at, updated_at) VALUES (?, 'usenet', ?, ?, ?)`,
			row.title, row.state, row.ts, row.ts,
		); err != nil {
			t.Fatal(err)
		}
	}

	checks = diagnostics.BuildPipelineChecks(ctx, dbm, diagnostics.PipelineOptions{
		MediaScope:           "both",
		StackMode:            "vibarr",
		TorrentsEnabled:      true,
		ReadyTorrent:         1,
		EnabledIndexers:      1,
		HealthyIndexers:      1,
		IndexersCounted:      true,
		VPNKillSwitchEnabled: true,
		VPNHealthy:           false,
		VPNStatus:            "disconnected",
		BackupsDir:           backupsDir,
		Now:                  now,
	})
	vpn := findCheck(t, checks, "Torrent VPN Guard")
	if vpn.Status != "error" || vpn.Action != "open_vpn" || !strings.Contains(vpn.Detail, "disconnected") {
		t.Fatalf("unhealthy kill-switch: got %+v, want error + open_vpn", vpn)
	}
	bk := findCheck(t, checks, "Backup Freshness")
	if bk.Status != "warn" || bk.Action != "open_backups" || !strings.Contains(bk.Detail, "10 days old") {
		t.Fatalf("stale backup: got %+v, want warn + open_backups", bk)
	}
	stuck := findCheck(t, checks, "Stuck & Failed Downloads")
	if stuck.Status != "warn" || stuck.Action != "open_queue" || !strings.Contains(stuck.Detail, "3 download(s)") {
		t.Fatalf("stuck downloads: got %+v, want warn for 3 downloads + open_queue", stuck)
	}

	// 3. Fresh backup (2 days old) + healthy VPN tunnel -> both ok; RunDoctorWithOptions integrates all checks.
	twoDaysAgo := now.Add(-2 * 24 * time.Hour)
	if err := os.Chtimes(backupFile, twoDaysAgo, twoDaysAgo); err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.ExecContext(ctx, "DELETE FROM downloads WHERE state IN ('failed', 'completed', 'unpacked')"); err != nil {
		t.Fatal(err)
	}

	rep := diagnostics.RunDoctorWithOptions(ctx, dbm, diagnostics.DoctorOptions{
		ConfigDir:   dir,
		DiskFloorGB: 1.0,
		Pipeline: &diagnostics.PipelineOptions{
			MediaScope:           "both",
			StackMode:            "vibarr",
			TorrentsEnabled:      true,
			ReadyTorrent:         1,
			EnabledIndexers:      2,
			HealthyIndexers:      2,
			IndexersCounted:      true,
			VPNKillSwitchEnabled: true,
			VPNHealthy:           true,
			VPNStatus:            "connected",
			BackupsDir:           backupsDir,
			Now:                  now,
		},
	})
	if c := findCheck(t, rep.Checks, "Torrent VPN Guard"); c.Status != "ok" {
		t.Fatalf("connected kill-switch: got %+v, want ok", c)
	}
	if c := findCheck(t, rep.Checks, "Backup Freshness"); c.Status != "ok" {
		t.Fatalf("fresh 2d backup: got %+v, want ok", c)
	}
	if c := findCheck(t, rep.Checks, "Stuck & Failed Downloads"); c.Status != "ok" {
		t.Fatalf("clean queue: got %+v, want ok", c)
	}
}

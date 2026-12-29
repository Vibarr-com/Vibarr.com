package downloads_test

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
)

func TestRuntimeThrottleNeverOverwritesPersistentLimits(t *testing.T) {
	svc, _, staging, _ := builtInPair(t)
	ctx := context.Background()

	// Set persistent user download cap to 10,000 KiB/s on both built-in engines.
	if _, err := svc.ControlSpeedLimit(ctx, downloads.SpeedLimitInput{LimitKBps: 10000}); err != nil {
		t.Fatalf("ControlSpeedLimit: %v", err)
	}
	tCfg := svc.TorrentSettings(ctx)
	tCfg.UploadLimitKBps = 5000
	if _, err := svc.SaveTorrentSettings(ctx, tCfg); err != nil {
		t.Fatalf("SaveTorrentSettings: %v", err)
	}

	engineJSONPath := filepath.Join(staging, ".vibarr-usenet", "engine.json")
	beforeDisk, err := os.ReadFile(engineJSONPath)
	if err != nil {
		t.Fatalf("read engine.json before runtime throttle: %v", err)
	}

	// Apply tighter runtime throttle (2048 KiB/s down, 512 KiB/s up).
	svc.SetRuntimeThrottleBps(2048*1024, 512*1024)
	downBps, upBps := svc.RuntimeThrottleBps()
	if downBps != 2048*1024 || upBps != 512*1024 {
		t.Fatalf("RuntimeThrottleBps = (%d, %d), want (%d, %d)", downBps, upBps, 2048*1024, 512*1024)
	}

	// PollClientSpeedLimits must report effective = min(user, runtime) = 2048 KiB/s so Queue Guard
	// sees the throttled limit and never false-strikes downloads.
	for _, cl := range svc.PollClientSpeedLimits(ctx) {
		if cl.LimitKBps != 2048 || cl.LimitBps != 2048*1024 {
			t.Fatalf("PollClientSpeedLimits(%s) = %+v, want 2048 KiB/s effective", cl.ClientName, cl)
		}
	}

	// Live torrent engine config must reflect effective limits while SQLite settings keep 10000/5000.
	liveEngCfg := svc.BuiltInTorrent(ctx).Config()
	if liveEngCfg.DownloadLimitKBps != 2048 || liveEngCfg.UploadLimitKBps != 512 {
		t.Fatalf("live torrent limits = (%d, %d), want (2048, 512)", liveEngCfg.DownloadLimitKBps, liveEngCfg.UploadLimitKBps)
	}
	savedTorrentCfg := svc.TorrentSettings(ctx)
	if savedTorrentCfg.DownloadLimitKBps != 10000 || savedTorrentCfg.UploadLimitKBps != 5000 {
		t.Fatalf("SQLite torrent settings overwritten: got (%d, %d), want (10000, 5000)",
			savedTorrentCfg.DownloadLimitKBps, savedTorrentCfg.UploadLimitKBps)
	}

	// engine.json on disk must remain byte-for-byte identical!
	afterDisk, err := os.ReadFile(engineJSONPath)
	if err != nil {
		t.Fatalf("read engine.json after runtime throttle: %v", err)
	}
	if string(afterDisk) != string(beforeDisk) {
		t.Fatalf("engine.json was modified by runtime throttle: before=%s after=%s", beforeDisk, afterDisk)
	}

	// When runtime override (20000 KiB/s) is higher than user limit (10000 KiB/s), user limit wins.
	svc.SetRuntimeThrottleBps(20000*1024, 0)
	for _, cl := range svc.PollClientSpeedLimits(ctx) {
		if cl.LimitKBps != 10000 {
			t.Fatalf("PollClientSpeedLimits(%s) = %d KiB/s, want user cap 10000 KiB/s", cl.ClientName, cl.LimitKBps)
		}
	}

	// Clearing runtime throttle restores full user limit (10000 / 5000).
	svc.SetRuntimeThrottleBps(0, 0)
	for _, cl := range svc.PollClientSpeedLimits(ctx) {
		if cl.LimitKBps != 10000 {
			t.Fatalf("restored PollClientSpeedLimits(%s) = %d, want 10000", cl.ClientName, cl.LimitKBps)
		}
	}
	restoredEngCfg := svc.BuiltInTorrent(ctx).Config()
	if restoredEngCfg.DownloadLimitKBps != 10000 || restoredEngCfg.UploadLimitKBps != 5000 {
		t.Fatalf("restored live torrent limits = (%d, %d), want (10000, 5000)",
			restoredEngCfg.DownloadLimitKBps, restoredEngCfg.UploadLimitKBps)
	}
}

func TestRuntimeThrottleCapsUnlimitedUserClients(t *testing.T) {
	svc, _, _, _ := builtInPair(t)
	ctx := context.Background()

	// User limits are 0 (unlimited).
	for _, cl := range svc.PollClientSpeedLimits(ctx) {
		if cl.LimitBps != 0 {
			t.Fatalf("initial limit = %+v, want 0", cl)
		}
	}

	svc.SetRuntimeThrottleBps(3072*1024, 768*1024)
	for _, cl := range svc.PollClientSpeedLimits(ctx) {
		if cl.LimitKBps != 3072 {
			t.Fatalf("throttled unlimited client %s = %+v, want 3072 KiB/s", cl.ClientName, cl)
		}
	}
	svc.SetRuntimeThrottleBps(0, 0)
	for _, cl := range svc.PollClientSpeedLimits(ctx) {
		if cl.LimitBps != 0 {
			t.Fatalf("cleared client %s = %+v, want 0", cl.ClientName, cl)
		}
	}
}

func TestCinemaPriorityControllerHysteresisAndQuietHours(t *testing.T) {
	svc, dbm, _, _ := builtInPair(t)
	ctx := context.Background()

	// Start at 14:00 UTC (outside quiet hours 22:00..06:00).
	curTime := time.Date(2026, 6, 15, 14, 0, 0, 0, time.UTC)
	var remoteStreams atomic.Int32
	var lanStreams atomic.Int32

	ctrl := svc.CinemaPriority()
	ctrl.SetClockForTest(func() time.Time { return curTime })
	ctrl.SetLocationResolver(func(context.Context) *time.Location { return time.UTC })
	ctrl.SetStreamObserver(func(context.Context) downloads.ActiveStreamSample {
		return downloads.ActiveStreamSample{
			RemotePlaying: int(remoteStreams.Load()),
			LANPlaying:    int(lanStreams.Load()),
		}
	})

	_, err := downloads.SaveCinemaPriorityConfig(ctx, dbm, downloads.CinemaPriorityConfig{
		Enabled:            true,
		StreamDownloadKBps: 2048,
		StreamUploadKBps:   512,
		CooldownSeconds:    60,
		QuietHoursEnabled:  true,
		QuietStartHour:     22,
		QuietEndHour:       6,
		QuietDownloadKBps:  6144,
		QuietUploadKBps:    1536,
	})
	if err != nil {
		t.Fatalf("SaveCinemaPriorityConfig: %v", err)
	}

	// 1. LAN-only stream does not trigger remote stream throttle by default.
	lanStreams.Store(2)
	st := ctrl.Evaluate(ctx)
	if st.Active || st.RuntimeDownloadBps != 0 {
		t.Fatalf("LAN-only stream should not throttle by default: %+v", st)
	}

	// 2. Remote stream starts -> immediate throttle to 2048 / 512 KiB/s.
	remoteStreams.Store(1)
	st = ctrl.Evaluate(ctx)
	if !st.Active || st.Reason != "remote_stream" || st.RuntimeDownloadKBps != 2048 || st.RuntimeUploadKBps != 512 {
		t.Fatalf("remote stream active status = %+v", st)
	}

	// 3. Remote stream stops -> 60s hysteresis cooldown keeps throttle active at +30s and +59s.
	remoteStreams.Store(0)
	curTime = curTime.Add(30 * time.Second)
	st = ctrl.Evaluate(ctx)
	if !st.Active || !st.InCooldown || st.Reason != "stream_cooldown" || st.CooldownRemainingSec != 30 || st.RuntimeDownloadKBps != 2048 {
		t.Fatalf("at +30s cooldown status = %+v", st)
	}
	curTime = curTime.Add(29 * time.Second)
	st = ctrl.Evaluate(ctx)
	if !st.Active || !st.InCooldown || st.CooldownRemainingSec != 1 {
		t.Fatalf("at +59s cooldown status = %+v", st)
	}

	// 4. At +60s cooldown expires -> full speed restored (0 override).
	curTime = curTime.Add(1 * time.Second)
	st = ctrl.Evaluate(ctx)
	if st.Active || st.InCooldown || st.RuntimeDownloadBps != 0 || st.RuntimeUploadBps != 0 {
		t.Fatalf("at +60s expected full speed restored, got %+v", st)
	}

	// 5. Midnight-crossover quiet hours: 23:30 UTC and 02:15 UTC apply quiet cap (6144 / 1536),
	// and if a remote stream starts during quiet hours, tighter stream cap (2048 / 512) wins!
	curTime = time.Date(2026, 6, 15, 23, 30, 0, 0, time.UTC)
	st = ctrl.Evaluate(ctx)
	if !st.Active || !st.QuietHoursActive || st.Reason != "quiet_hours" || st.RuntimeDownloadKBps != 6144 {
		t.Fatalf("at 23:30 quiet hours status = %+v", st)
	}

	curTime = time.Date(2026, 6, 16, 2, 15, 0, 0, time.UTC)
	remoteStreams.Store(1)
	st = ctrl.Evaluate(ctx)
	if !st.Active || !st.QuietHoursActive || !st.StreamThrottleActive || st.RuntimeDownloadKBps != 2048 || st.RuntimeUploadKBps != 512 {
		t.Fatalf("combined stream + midnight quiet hours expected min cap 2048/512, got %+v", st)
	}

	// 6. At 06:00 UTC quiet hours end and after 60s without streams full speed returns.
	remoteStreams.Store(0)
	curTime = time.Date(2026, 6, 16, 6, 5, 0, 0, time.UTC)
	st = ctrl.Evaluate(ctx)
	if st.Active || st.QuietHoursActive || st.RuntimeDownloadBps != 0 {
		t.Fatalf("at 06:05 expected quiet hours & cooldown inactive, got %+v", st)
	}
}

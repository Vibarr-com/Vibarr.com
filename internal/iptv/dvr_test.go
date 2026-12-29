package iptv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// makeMockFFmpeg builds a helper executable that records argv and environment to inspectDir,
// then streams stdin bytes straight to stdout so DVR tests verify argument/env hygiene deterministically.
func makeMockFFmpeg(t *testing.T) (binPath, inspectDir string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell mock ffmpeg used on unix test hosts")
	}
	inspectDir = t.TempDir()
	binPath = filepath.Join(inspectDir, "mock-ffmpeg")
	script := fmt.Sprintf(`#!/bin/sh
idx=$(ls "%s"/args.* 2>/dev/null | wc -l | tr -d ' ')
printf '%%s\n' "$@" > "%s/args.$idx"
env > "%s/env.$idx"
exec cat
`, inspectDir, inspectDir, inspectDir)
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock ffmpeg: %v", err)
	}
	return binPath, inspectDir
}

func startInfiniteTSServer(t *testing.T, payload string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		w.WriteHeader(http.StatusOK)
		chunk := make([]byte, 188)
		chunk[0] = 0x47 // MPEG-TS sync byte
		copy(chunk[4:], []byte(payload))
		for {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(15 * time.Millisecond):
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDVRSecurityHygieneDetachedLifecycleAndSanitizedPath(t *testing.T) {
	t.Setenv("VIBARR_MASTER_KEY_CANARY", "SUPER_SECRET_ENV_CANARY")

	svc, _ := newMultiviewTestService(t)
	ffBin, inspectDir := makeMockFFmpeg(t)
	svc.FFmpegPath = func() string { return ffBin }

	up := startInfiniteTSServer(t, "LIVE-MPEGTS-DATA")
	t.Cleanup(svc.ShutdownDVR)

	// Embed credentials in URL and adversarial characters in channel & EPG program names.
	streamURL := strings.Replace(up.URL, "http://", "http://CANARY_IPT_USER:CANARY_IPT_PASS@", 1) + "/live/stream.ts?token=CANARY_URL_TOK"
	m3u := "#EXTM3U\n" +
		`#EXTINF:-1 tvg-id="sport.1",--Sports / Arena: *HD*` + "\n" +
		streamURL + "\n"
	pl, err := svc.CreatePlaylist(context.Background(), SourceInput{
		Name: "Provider", Content: m3u, Filename: "p.m3u",
	})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(context.Background(), pl.ID); err != nil {
		t.Fatalf("SyncPlaylist: %v", err)
	}

	epgXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><tv>
  <channel id="sport.1"><display-name>Sports Arena</display-name></channel>
  <programme start="%s +0000" stop="%s +0000" channel="sport.1">
    <title>-i http://evil.invalid/ ../../etc/passwd : Championship Finals?</title>
  </programme>
</tv>`,
		testNow.Add(-15*time.Minute).Format("20060102150405"),
		testNow.Add(35*time.Minute).Format("20060102150405"),
	)
	epgSrc, err := svc.CreateEPGSource(context.Background(), SourceInput{
		Name: "Guide", Content: epgXML, Filename: "g.xml",
	})
	if err != nil {
		t.Fatalf("CreateEPGSource: %v", err)
	}
	if _, err := svc.SyncEPG(context.Background(), epgSrc.ID); err != nil {
		t.Fatalf("SyncEPG: %v", err)
	}

	chans, err := svc.ListChannels(context.Background(), ChannelFilter{IncludeDisabled: true})
	if err != nil || len(chans) != 1 {
		t.Fatalf("ListChannels: %v (%d)", err, len(chans))
	}

	mediaRoot := t.TempDir()
	mgr := svc.DVR()
	mgr.FreeBytes = func(string) (uint64, error) { return 20 << 30, nil }

	// Pass a short-lived caller context and cancel it immediately after Start returns to verify detachment.
	reqCtx, cancelReq := context.WithCancel(context.Background())
	rec, err := mgr.Start(reqCtx, DVRStartInput{
		UserID:    1,
		Username:  "admin",
		ChannelID: chans[0].ID,
		MediaRoot: mediaRoot,
	})
	cancelReq()
	if err != nil {
		t.Fatalf("DVR Start: %v", err)
	}

	// Duration must default to EPG end (+35m) + 5m padding = 40 minutes.
	if rec.DurationMin != 40 {
		t.Fatalf("expected EPG + 5m duration 40, got %d", rec.DurationMin)
	}
	if !strings.HasSuffix(rec.Filename, ".ts") || strings.ContainsAny(rec.Filename, `/\:*?"<>|`) || strings.HasPrefix(rec.Filename, "-") || strings.HasPrefix(rec.Filename, ".") {
		t.Fatalf("unsafe sanitized filename: %q", rec.Filename)
	}
	wantDir := filepath.Join(mediaRoot, DVRFolderName)
	if filepath.Dir(rec.FilePath) != func() string { p, _ := filepath.EvalSymlinks(wantDir); return p }() {
		t.Fatalf("recording path escaped Live Recordings folder: %q", rec.FilePath)
	}

	// Wait until bytes arrive despite caller context having been cancelled.
	deadline := time.Now().Add(5 * time.Second)
	for {
		cur, ok := mgr.Get(rec.ID)
		if ok && cur.BytesWritten >= 376 {
			if cur.Status != DVRStatusRecording {
				t.Fatalf("recording died when caller request context cancelled: %+v", cur)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for DVR bytes; last=%+v", rec)
		}
		time.Sleep(20 * time.Millisecond)
	}

	stopped, err := mgr.Stop(context.Background(), rec.ID)
	if err != nil {
		t.Fatalf("DVR Stop: %v", err)
	}
	if stopped.Status != DVRStatusStopped || stopped.StopReason != "user_stopped" || stopped.BytesWritten < 376 {
		t.Fatalf("unexpected stopped recording state: %+v", stopped)
	}

	// Inspect ffmpeg argv and env captured by the mock binary.
	argsRaw, err := os.ReadFile(filepath.Join(inspectDir, "args.0"))
	if err != nil {
		t.Fatalf("read captured args: %v", err)
	}
	argsText := string(argsRaw)
	for _, forbidden := range []string{
		"http://", "https://", "127.0.0.1", "CANARY_IPT_USER", "CANARY_IPT_PASS",
		"CANARY_URL_TOK", "evil.invalid", "passwd", "Championship", mediaRoot, ".ts",
	} {
		if strings.Contains(argsText, forbidden) {
			t.Fatalf("ffmpeg CLI arguments leaked %q:\n%s", forbidden, argsText)
		}
	}
	if !strings.Contains(argsText, "pipe:0") || !strings.Contains(argsText, "pipe:1") {
		t.Fatalf("expected pipe:0 -> pipe:1 ffmpeg args, got:\n%s", argsText)
	}

	envRaw, err := os.ReadFile(filepath.Join(inspectDir, "env.0"))
	if err != nil {
		t.Fatalf("read captured env: %v", err)
	}
	envText := string(envRaw)
	if strings.Contains(envText, "VIBARR_") || strings.Contains(envText, "SUPER_SECRET_ENV_CANARY") {
		t.Fatalf("ffmpeg environment leaked VIBARR_* variable:\n%s", envText)
	}
	if !strings.Contains(envText, "LC_NUMERIC=C") {
		t.Fatalf("expected LC_NUMERIC=C in ffmpeg env")
	}

	diskBytes, err := os.ReadFile(stopped.FilePath)
	if err != nil || !bytes.Contains(diskBytes, []byte("LIVE-MPEGTS-DATA")) {
		t.Fatalf("expected recorded MPEG-TS payload on disk, len=%d err=%v", len(diskBytes), err)
	}
}

func TestDVRSymlinkAndTrashRefusal(t *testing.T) {
	svc, _ := newMultiviewTestService(t)
	ffBin, _ := makeMockFFmpeg(t)
	svc.FFmpegPath = func() string { return ffBin }
	up := startInfiniteTSServer(t, "TS")
	t.Cleanup(svc.ShutdownDVR)

	chans := seedSingleChannel(t, svc, up.URL+"/1.ts", true)
	mgr := svc.DVR()
	mgr.FreeBytes = func(string) (uint64, error) { return 20 << 30, nil }

	// 1. Trash path refused.
	trashRoot := filepath.Join(t.TempDir(), ".vibarr-trash")
	if err := os.MkdirAll(trashRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Start(context.Background(), DVRStartInput{
		UserID: 1, ChannelID: chans[0].ID, MediaRoot: trashRoot,
	}); err == nil {
		t.Fatal("expected .vibarr-trash root to be refused")
	}

	// 2. Symlinked Live Recordings directory refused.
	mediaRoot := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(mediaRoot, DVRFolderName)); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := mgr.Start(context.Background(), DVRStartInput{
		UserID: 1, ChannelID: chans[0].ID, MediaRoot: mediaRoot,
	}); err == nil {
		t.Fatal("expected symlinked Live Recordings directory to be refused")
	}
}

func TestDVRFreeSpaceFloorAndAuthRevocationAndConcurrencyCap(t *testing.T) {
	svc, _ := newMultiviewTestService(t)
	ffBin, _ := makeMockFFmpeg(t)
	svc.FFmpegPath = func() string { return ffBin }
	up := startInfiniteTSServer(t, "TS")
	t.Cleanup(svc.ShutdownDVR)

	chans := seedSingleChannel(t, svc, up.URL+"/1.ts", true)
	mediaRoot := t.TempDir()

	mgr := svc.DVR()
	mgr.AuthCheckInterval = 30 * time.Millisecond
	mgr.DiskCheckInterval = 30 * time.Millisecond

	var freeSpace atomic.Uint64
	freeSpace.Store(1 << 30) // 1 GiB (< 2 GiB floor)
	mgr.FreeBytes = func(string) (uint64, error) { return freeSpace.Load(), nil }

	// Initial start below 2 GiB floor is rejected.
	if _, err := mgr.Start(context.Background(), DVRStartInput{
		UserID: 1, ChannelID: chans[0].ID, MediaRoot: mediaRoot, DurationMin: 500,
	}); !errors.Is(err, ErrDVRInsufficientSpace) {
		t.Fatalf("expected ErrDVRInsufficientSpace, got %v", err)
	}

	// Raise free space to 20 GiB; verify duration clamping (500 -> 240) and mid-recording auth revocation.
	freeSpace.Store(20 << 30)
	var authOK atomic.Bool
	authOK.Store(true)

	rec1, err := mgr.Start(context.Background(), DVRStartInput{
		UserID:      2,
		Username:    "viewer",
		ChannelID:   chans[0].ID,
		DurationMin: 500,
		MediaRoot:   mediaRoot,
		AuthCheck:   authOK.Load,
	})
	if err != nil {
		t.Fatalf("Start rec1: %v", err)
	}
	if rec1.DurationMin != MaxDVRDurationMinutes {
		t.Fatalf("expected duration clamped to %d, got %d", MaxDVRDurationMinutes, rec1.DurationMin)
	}

	// Start a second concurrent recording (household max = 2) and confirm a third is refused.
	rec2, err := mgr.Start(context.Background(), DVRStartInput{
		UserID:      1,
		Username:    "owner",
		ChannelID:   chans[0].ID,
		DurationMin: -5, // clamps to 1
		MediaRoot:   mediaRoot,
	})
	if err != nil {
		t.Fatalf("Start rec2: %v", err)
	}
	if rec2.DurationMin != MinDVRDurationMinutes {
		t.Fatalf("expected duration clamped to %d, got %d", MinDVRDurationMinutes, rec2.DurationMin)
	}

	if _, err := mgr.Start(context.Background(), DVRStartInput{
		UserID: 1, ChannelID: chans[0].ID, MediaRoot: mediaRoot,
	}); !errors.Is(err, ErrDVRLimitReached) {
		t.Fatalf("expected ErrDVRLimitReached on 3rd concurrent recording, got %v", err)
	}

	// Revoke auth on rec1 -> stops automatically with stop_reason="access_revoked".
	authOK.Store(false)
	waitRecordingDone(t, mgr, rec1.ID, "access_revoked")

	// Drop free disk space below 2 GiB -> rec2 stops automatically with stop_reason="low_disk_space".
	freeSpace.Store(512 << 20)
	waitRecordingDone(t, mgr, rec2.ID, "low_disk_space")
}

func TestDVRRecordsHLSPlaylistViaInternalGoPipe(t *testing.T) {
	svc, _ := newMultiviewTestService(t)
	ffBin, inspectDir := makeMockFFmpeg(t)
	svc.FFmpegPath = func() string { return ffBin }
	t.Cleanup(svc.ShutdownDVR)

	var hlsSrv *httptest.Server
	hlsSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1500000\nvariant.m3u8\n")
		case "/variant.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2.0,\n%s/seg1.ts\n#EXTINF:2.0,\n%s/seg2.ts\n#EXT-X-ENDLIST\n", hlsSrv.URL, hlsSrv.URL)
		case "/seg1.ts", "/seg2.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			_, _ = io.WriteString(w, "HLS_SEG:"+r.URL.Path+"|")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(hlsSrv.Close)

	chans := seedSingleChannel(t, svc, hlsSrv.URL+"/master.m3u8", true)
	mediaRoot := t.TempDir()
	mgr := svc.DVR()
	mgr.FreeBytes = func(string) (uint64, error) { return 20 << 30, nil }

	rec, err := mgr.Start(context.Background(), DVRStartInput{
		UserID: 1, ChannelID: chans[0].ID, MediaRoot: mediaRoot,
	})
	if err != nil {
		t.Fatalf("Start HLS DVR: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		cur, ok := mgr.Get(rec.ID)
		if ok && cur.Status == DVRStatusCompleted {
			data, rerr := os.ReadFile(cur.FilePath)
			if rerr != nil || string(data) != "HLS_SEG:/seg1.ts|HLS_SEG:/seg2.ts|" {
				t.Fatalf("unexpected HLS recorded payload %q (err=%v)", string(data), rerr)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("HLS recording did not complete in time; cur=%+v", rec)
		}
		time.Sleep(20 * time.Millisecond)
	}

	argsRaw, _ := os.ReadFile(filepath.Join(inspectDir, "args.0"))
	if strings.Contains(string(argsRaw), "m3u8") || strings.Contains(string(argsRaw), "127.0.0.1") {
		t.Fatalf("HLS URL leaked to ffmpeg args: %s", string(argsRaw))
	}
}

func seedSingleChannel(t *testing.T, svc *Service, url string, kidSafe bool) []Channel {
	t.Helper()
	m3u := "#EXTM3U\n#EXTINF:-1 tvg-id=\"c1\",Channel One\n" + url + "\n"
	pl, err := svc.CreatePlaylist(context.Background(), SourceInput{
		Name: "Test", Content: m3u, Filename: "test.m3u",
	})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(context.Background(), pl.ID); err != nil {
		t.Fatalf("SyncPlaylist: %v", err)
	}
	chans, err := svc.ListChannels(context.Background(), ChannelFilter{IncludeDisabled: true})
	if err != nil || len(chans) != 1 {
		t.Fatalf("ListChannels: %v", err)
	}
	if kidSafe {
		ks := true
		if _, err := svc.UpdateChannel(context.Background(), chans[0].ID, ChannelUpdate{KidSafe: &ks}); err != nil {
			t.Fatalf("UpdateChannel kid_safe: %v", err)
		}
	}
	return chans
}

func waitRecordingDone(t *testing.T, mgr *DVRManager, id, wantReason string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		cur, ok := mgr.Get(id)
		if ok && cur.Status != DVRStatusRecording {
			if cur.Status != DVRStatusStopped || cur.StopReason != wantReason {
				t.Fatalf("recording %s finished with status=%q reason=%q, want stopped/%q", id, cur.Status, cur.StopReason, wantReason)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("recording %s did not stop in time (want reason %q)", id, wantReason)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

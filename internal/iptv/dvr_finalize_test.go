package iptv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// makeTrailerFFmpeg copies stdin to stdout and then, like a real muxer, writes a last block on exit.
func makeTrailerFFmpeg(t *testing.T, trailerBytes int) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell mock ffmpeg used on unix test hosts")
	}
	bin := filepath.Join(t.TempDir(), "mock-ffmpeg")
	script := "#!/bin/sh\ncat\nhead -c " + strconv.Itoa(trailerBytes) + " /dev/zero\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock ffmpeg: %v", err)
	}
	return bin
}

func TestDVRKeepsTheLastBytesFFmpegWritesOnExit(t *testing.T) {
	const body, trailer = 4096, 8192
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write(make([]byte, body))
	}))
	t.Cleanup(up.Close)

	svc, _ := newMultiviewTestService(t)
	ffBin := makeTrailerFFmpeg(t, trailer)
	svc.FFmpegPath = func() string { return ffBin }
	t.Cleanup(svc.ShutdownDVR)
	chans := seedSingleChannel(t, svc, up.URL+"/1.ts", false)
	mgr := svc.DVR()
	mgr.FreeBytes = func(string) (uint64, error) { return 100 << 30, nil }
	mgr.MaxConcurrent = 1

	for i := 0; i < 25; i++ {
		rec, err := mgr.Start(context.Background(), DVRStartInput{
			UserID: 1, ChannelID: chans[0].ID, MediaRoot: t.TempDir(), DurationMin: 5,
		})
		if err != nil {
			t.Fatalf("Start %d: %v", i, err)
		}
		deadline := time.Now().Add(10 * time.Second)
		var cur DVRRecording
		for {
			cur, _ = mgr.Get(rec.ID)
			if cur.Status != DVRStatusRecording {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("recording %d did not finish", i)
			}
			time.Sleep(5 * time.Millisecond)
		}
		if cur.Status != DVRStatusStopped || cur.BytesWritten != body+trailer {
			t.Fatalf("recording %d: status=%q reason=%q bytes=%d, want stopped with %d bytes",
				i, cur.Status, cur.StopReason, cur.BytesWritten, body+trailer)
		}
	}
}

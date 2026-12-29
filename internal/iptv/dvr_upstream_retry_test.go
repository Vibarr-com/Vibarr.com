package iptv

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func waitDVRFinished(t *testing.T, mgr *DVRManager, id string) DVRRecording {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		cur, _ := mgr.Get(id)
		if cur.Status != "" && cur.Status != DVRStatusRecording {
			return cur
		}
		if time.Now().After(deadline) {
			t.Fatal("recording did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func startDVRFrom(t *testing.T, upstream http.Handler, path string) (*DVRManager, DVRRecording) {
	t.Helper()
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)
	svc, _ := newMultiviewTestService(t)
	ffBin, _ := makeMockFFmpeg(t)
	svc.FFmpegPath = func() string { return ffBin }
	t.Cleanup(svc.ShutdownDVR)
	chans := seedSingleChannel(t, svc, up.URL+path, false)
	mgr := svc.DVR()
	mgr.HLSRetryWait = 10 * time.Millisecond
	mgr.FreeBytes = func(string) (uint64, error) { return 100 << 30, nil }
	rec, err := mgr.Start(context.Background(), DVRStartInput{
		UserID: 1, ChannelID: chans[0].ID, MediaRoot: t.TempDir(), DurationMin: 60,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return mgr, rec
}

func TestDVRDoesNotCallAStreamThatEndedEarlyCompleted(t *testing.T) {
	mgr, rec := startDVRFrom(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write(make([]byte, 4096))
	}), "/1.ts")
	cur := waitDVRFinished(t, mgr, rec.ID)
	if cur.Status != DVRStatusStopped || cur.StopReason != "upstream_error" || cur.BytesWritten != 4096 {
		t.Fatalf("status=%q reason=%q bytes=%d, want stopped/upstream_error with 4096 bytes kept",
			cur.Status, cur.StopReason, cur.BytesWritten)
	}
}

func TestDVRRidesOutShortHLSErrorsWithoutRepeatingVideo(t *testing.T) {
	var playlistHits, seg1Hits, seg2Hits atomic.Int64
	mgr, rec := startDVRFrom(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/live.m3u8":
			n := playlistHits.Add(1)
			if n == 2 {
				http.Error(w, "busy", http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXTINF:1.0,\nseg1.ts\n")
			if n > 2 {
				fmt.Fprint(w, "#EXTINF:1.0,\nseg2.ts\n#EXT-X-ENDLIST\n")
			}
		case "/seg1.ts":
			if seg1Hits.Add(1) == 1 {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, "first|")
		case "/seg2.ts":
			// The first answer breaks off half-way.
			w.Header().Set("Content-Length", "7")
			if seg2Hits.Add(1) == 1 {
				fmt.Fprint(w, "sec")
				return
			}
			fmt.Fprint(w, "second|")
		}
	}), "/live.m3u8")
	cur := waitDVRFinished(t, mgr, rec.ID)
	data, _ := os.ReadFile(cur.FilePath)
	if cur.Status != DVRStatusCompleted || string(data) != "first|second|" {
		t.Fatalf("status=%q reason=%q data=%q, want completed with first|second|", cur.Status, cur.StopReason, data)
	}
}

func TestDVRGivesUpWhenHLSSegmentsKeepFailing(t *testing.T) {
	var hits atomic.Int64
	mgr, rec := startDVRFrom(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/live.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprint(w, "#EXTM3U\n#EXTINF:1.0,\nseg1.ts\n#EXTINF:1.0,\nseg2.ts\n")
		case "/seg1.ts":
			fmt.Fprint(w, "first|")
		default:
			hits.Add(1)
			http.NotFound(w, r)
		}
	}), "/live.m3u8")
	cur := waitDVRFinished(t, mgr, rec.ID)
	if cur.Status != DVRStatusStopped || cur.StopReason != "upstream_error" || hits.Load() != dvrHLSTries {
		t.Fatalf("status=%q reason=%q tries=%d, want stopped/upstream_error after %d tries",
			cur.Status, cur.StopReason, hits.Load(), dvrHLSTries)
	}
}

func TestDVRThatReachedItsLengthIsCompletedEvenIfTheStreamEndIsSeenFirst(t *testing.T) {
	up := startInfiniteTSServer(t, "TS")
	svc, _ := newMultiviewTestService(t)
	ffBin, _ := makeMockFFmpeg(t)
	mgr := svc.DVR()
	mgr.FreeBytes = func(string) (uint64, error) { return 100 << 30, nil }
	mgr.AuthCheckInterval = 50 * time.Millisecond
	// The check is still running when the time is up, so both endings are waiting when it returns.
	slowCheck := func() bool { time.Sleep(400 * time.Millisecond); return true }
	for i := 0; i < 8; i++ {
		out := filepath.Join(t.TempDir(), "out.ts")
		f, err := os.Create(out)
		if err != nil {
			t.Fatal(err)
		}
		job := &dvrJob{rec: DVRRecording{ID: fmt.Sprint("rec-", i)}, stopCh: make(chan struct{}), doneCh: make(chan struct{})}
		mgr.runRecording(context.Background(), job, ffBin, StreamTarget{URL: up.URL + "/1.ts"}, f, out, 300*time.Millisecond, slowCheck)
		if job.rec.StopReason != "duration_completed" {
			t.Fatalf("run %d: status=%q reason=%q, want reason duration_completed", i, job.rec.Status, job.rec.StopReason)
		}
	}
}

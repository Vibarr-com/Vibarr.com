package iptv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDVRDoesNotCallACutOffRecordingCompleted(t *testing.T) {
	// The provider promises more data than it sends and drops the connection.
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		w.Header().Set("Content-Length", "1000000")
		_, _ = w.Write(make([]byte, 4096))
	}))
	t.Cleanup(up.Close)

	svc, _ := newMultiviewTestService(t)
	ffBin, _ := makeMockFFmpeg(t)
	svc.FFmpegPath = func() string { return ffBin }
	t.Cleanup(svc.ShutdownDVR)
	chans := seedSingleChannel(t, svc, up.URL+"/1.ts", false)
	mgr := svc.DVR()
	mgr.FreeBytes = func(string) (uint64, error) { return 100 << 30, nil }

	rec, err := mgr.Start(context.Background(), DVRStartInput{
		UserID: 1, ChannelID: chans[0].ID, MediaRoot: t.TempDir(), DurationMin: 60,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		cur, _ := mgr.Get(rec.ID)
		if cur.Status != DVRStatusRecording {
			if cur.Status != DVRStatusStopped || cur.StopReason != "upstream_error" || cur.BytesWritten == 0 {
				t.Fatalf("status=%q reason=%q bytes=%d, want stopped/upstream_error with the partial file kept",
					cur.Status, cur.StopReason, cur.BytesWritten)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("recording did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

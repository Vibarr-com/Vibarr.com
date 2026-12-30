package iptv

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDVREndsWhenAnHLSSegmentStopsSendingData(t *testing.T) {
	var up *httptest.Server
	up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/live.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2.0,\n%s/seg1.ts\n", up.URL)
		case "/seg1.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			_, _ = w.Write(make([]byte, 1024))
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(up.Close)

	svc, _ := newMultiviewTestService(t)
	svc.streamStall = 300 * time.Millisecond
	ffBin, _ := makeMockFFmpeg(t)
	svc.FFmpegPath = func() string { return ffBin }
	t.Cleanup(svc.ShutdownDVR)
	chans := seedSingleChannel(t, svc, up.URL+"/live.m3u8", false)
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
			if cur.StopReason != "upstream_error" {
				t.Fatalf("status=%q reason=%q, want reason upstream_error", cur.Status, cur.StopReason)
			}
			return
		}
		if time.Now().After(deadline) {
			_, _ = mgr.Stop(context.Background(), rec.ID)
			t.Fatal("recording kept its slot while the provider sent nothing")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

package iptv

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDVRDoesNotRecordTheSameSegmentsAgainOnLongHLSPlaylists(t *testing.T) {
	const segments = 300
	var firstSegHits, playlistHits atomic.Int64
	var up *httptest.Server
	up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/live.m3u8" {
			playlistHits.Add(1)
			var b strings.Builder
			b.WriteString("#EXTM3U\n#EXT-X-TARGETDURATION:1\n")
			for i := 0; i < segments; i++ {
				fmt.Fprintf(&b, "#EXTINF:1.0,\n%s/seg%d.ts\n", up.URL, i)
			}
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte(b.String()))
			return
		}
		if r.URL.Path == "/seg0.ts" {
			firstSegHits.Add(1)
		}
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write([]byte("S"))
	}))
	t.Cleanup(up.Close)

	svc, _ := newMultiviewTestService(t)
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
	deadline := time.Now().Add(30 * time.Second)
	for playlistHits.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	stopped, _ := mgr.Stop(context.Background(), rec.ID)
	if playlistHits.Load() < 3 {
		t.Fatalf("playlist was only read %d times", playlistHits.Load())
	}
	if n := firstSegHits.Load(); n != 1 {
		t.Fatalf("first segment was downloaded %d times, want once", n)
	}
	if stopped.BytesWritten > segments {
		t.Fatalf("recording holds %d bytes for %d one-byte segments", stopped.BytesWritten, segments)
	}
}

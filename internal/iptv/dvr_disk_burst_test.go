package iptv

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestDVRChecksFreeSpaceByBytesWrittenNotOnlyByClock(t *testing.T) {
	svc, _ := newMultiviewTestService(t)
	ffBin, _ := makeMockFFmpeg(t)
	svc.FFmpegPath = func() string { return ffBin }
	up := startInfiniteTSServer(t, "TS")
	t.Cleanup(svc.ShutdownDVR)
	chans := seedSingleChannel(t, svc, up.URL+"/1.ts", false)

	mgr := svc.DVR()
	// The clock check is far away, as it is for a fast stream that fills the disk within a minute.
	mgr.DiskCheckInterval = time.Hour
	mgr.DiskCheckBytes = 1024
	var free atomic.Uint64
	free.Store(100 << 30)
	mgr.FreeBytes = func(string) (uint64, error) { return free.Load(), nil }

	rec, err := mgr.Start(context.Background(), DVRStartInput{
		UserID: 1, ChannelID: chans[0].ID, MediaRoot: t.TempDir(), DurationMin: 5,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	free.Store(1 << 30)

	deadline := time.Now().Add(20 * time.Second)
	for {
		cur, _ := mgr.Get(rec.ID)
		if cur.Status != DVRStatusRecording {
			if cur.Status != DVRStatusStopped || cur.StopReason != "low_disk_space" {
				t.Fatalf("status=%q reason=%q, want stopped/low_disk_space", cur.Status, cur.StopReason)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("recording kept writing below the free-space floor")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

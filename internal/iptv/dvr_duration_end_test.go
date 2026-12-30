package iptv

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestDVRFullLengthRecordingIsCompletedEvenWhenACheckRunsLate(t *testing.T) {
	svc, _ := newMultiviewTestService(t)
	ffBin, _ := makeMockFFmpeg(t)
	up := startInfiniteTSServer(t, "TS")
	t.Cleanup(svc.ShutdownDVR)

	mgr := svc.DVR()
	mgr.FreeBytes = func(string) (uint64, error) { return 100 << 30, nil }
	mgr.AuthCheckInterval = 50 * time.Millisecond

	for i := 0; i < 6; i++ {
		path := filepath.Join(t.TempDir(), "rec.ts")
		out, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		job := &dvrJob{
			rec:    DVRRecording{ID: "rec-full-length-" + string(rune('a'+i)), Status: DVRStatusRecording},
			stopCh: make(chan struct{}),
			doneCh: make(chan struct{}),
		}
		mgr.mu.Lock()
		mgr.active[job.rec.ID] = job
		mgr.mu.Unlock()

		// The first access check is still running when the recording time ends.
		var calls atomic.Int32
		slowCheck := func() bool {
			if calls.Add(1) == 1 {
				time.Sleep(2 * time.Second)
			}
			return true
		}
		go mgr.runRecording(context.Background(), job, ffBin, StreamTarget{URL: up.URL + "/1.ts"}, out, path, 400*time.Millisecond, slowCheck)

		select {
		case <-job.doneCh:
		case <-time.After(30 * time.Second):
			job.requestStop("user_stopped")
			<-job.doneCh
			t.Fatalf("recording %d did not finish", i)
		}
		cur, _ := mgr.Get(job.rec.ID)
		if cur.Status != DVRStatusCompleted || cur.StopReason != "duration_completed" {
			t.Fatalf("recording %d: status=%q reason=%q, want completed/duration_completed", i, cur.Status, cur.StopReason)
		}
	}
}

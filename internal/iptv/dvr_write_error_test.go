package iptv

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDVRStopsWhenTheRecordingFileCannotBeWritten(t *testing.T) {
	svc, _ := newMultiviewTestService(t)
	ffBin, _ := makeMockFFmpeg(t)
	up := startInfiniteTSServer(t, "TS")
	t.Cleanup(svc.ShutdownDVR)

	mgr := svc.DVR()
	mgr.FreeBytes = func(string) (uint64, error) { return 100 << 30, nil }

	// A handle that rejects every write stands in for a full quota or a dropped network share.
	path := filepath.Join(t.TempDir(), "rec.ts")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	readOnly, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	job := &dvrJob{
		rec:    DVRRecording{ID: "rec-write-error", Status: DVRStatusRecording},
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	mgr.mu.Lock()
	mgr.active[job.rec.ID] = job
	mgr.mu.Unlock()
	go mgr.runRecording(context.Background(), job, ffBin, StreamTarget{URL: up.URL + "/1.ts"}, readOnly, path, time.Minute, nil)

	select {
	case <-job.doneCh:
	case <-time.After(20 * time.Second):
		job.requestStop("user_stopped")
		<-job.doneCh
		t.Fatal("recording kept running after its file stopped accepting data")
	}
	cur, _ := mgr.Get(job.rec.ID)
	if cur.Status != DVRStatusFailed || cur.StopReason != "disk_write_error" {
		t.Fatalf("status=%q reason=%q, want failed/disk_write_error", cur.Status, cur.StopReason)
	}
}

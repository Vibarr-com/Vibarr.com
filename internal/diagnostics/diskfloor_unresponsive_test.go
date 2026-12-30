package diagnostics

import (
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// A mount that stops answering (a hung network share) must not stall the disk check: the stuck volume is
// reported as unresponsive, the other volumes are still measured, and repeated checks do not pile up
// more blocked probes on the same path.
func TestCheckDiskFloorDoesNotHangOnAnUnresponsiveVolume(t *testing.T) {
	root := t.TempDir()
	cfgDir := filepath.Join(root, "cfg")
	stageDir := t.TempDir()
	mediaDir := t.TempDir()

	origFn, origTimeout := freeSpaceFn, volumeProbeTimeout
	release := make(chan struct{})
	var stuckProbes atomic.Int32
	t.Cleanup(func() {
		close(release)
		freeSpaceFn, volumeProbeTimeout = origFn, origTimeout
	})
	volumeProbeTimeout = 100 * time.Millisecond
	freeSpaceFn = func(path string) (float64, error) {
		if path == stageDir {
			stuckProbes.Add(1)
			<-release
			return 0, nil
		}
		return 80.0, nil
	}

	check := func() DiskFloorReport {
		t.Helper()
		done := make(chan DiskFloorReport, 1)
		go func() { done <- CheckDiskFloor(cfgDir, stageDir, mediaDir, 10.0) }()
		select {
		case rep := <-done:
			return rep
		case <-time.After(5 * time.Second):
			t.Fatal("CheckDiskFloor is still blocked on the unresponsive volume")
			return DiskFloorReport{}
		}
	}

	rep := check()
	if rep.Staging.Err == "" {
		t.Fatalf("the unresponsive staging volume must be reported: %+v", rep.Staging)
	}
	if rep.Config.Err != "" || rep.Config.FreeGB != 80.0 {
		t.Errorf("config volume should still be measured: %+v", rep.Config)
	}
	if rep.Media == nil || rep.Media.Err != "" || rep.Media.FreeGB != 80.0 {
		t.Errorf("media volume should still be measured: %+v", rep.Media)
	}
	if rep.BrakeOn {
		t.Errorf("an unresponsive volume alone must not engage the brake: %+v", rep)
	}

	for i := 0; i < 5; i++ {
		if rep := check(); rep.Staging.Err == "" {
			t.Fatalf("check %d: unresponsive volume not reported", i)
		}
	}
	if n := stuckProbes.Load(); n != 1 {
		t.Errorf("%d probes are blocked on the same unresponsive path, want 1", n)
	}
}

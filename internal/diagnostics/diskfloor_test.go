package diagnostics

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckDiskFloorZeroWritesAndStagingBrake(t *testing.T) {
	root := t.TempDir()
	cfgDir := filepath.Join(root, "cfg")
	stageDir := filepath.Join(root, "staging")
	mediaDir := filepath.Join(root, "media")
	_ = os.MkdirAll(cfgDir, 0o755)
	_ = os.MkdirAll(stageDir, 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)

	origFn := freeSpaceFn
	t.Cleanup(func() { freeSpaceFn = origFn })

	// 1. Healthy config (80 GB) + low staging (3 GB < 10 GB floor) -> engages brake with trigger="staging"
	freeSpaceFn = func(path string) (float64, error) {
		switch path {
		case cfgDir:
			return 80.0, nil
		case stageDir:
			return 3.0, nil
		case mediaDir:
			return 500.0, nil
		default:
			return 50.0, nil
		}
	}
	rep := CheckDiskFloor(cfgDir, stageDir, mediaDir, 10.0)
	if !rep.BrakeOn || rep.Trigger != "staging" || rep.MinFreeGB != 3.0 {
		t.Fatalf("expected staging brake at 3.0 GB, got %+v", rep)
	}

	// Verify ZERO files were written into cfgDir
	entries, err := os.ReadDir(cfgDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("CheckDiskFloor must not write any files to configDir, found %d", len(entries))
	}

	// 2. Missing staging directory must NOT trigger a false brake
	rep2 := CheckDiskFloor(cfgDir, filepath.Join(root, "nonexistent"), mediaDir, 10.0)
	if rep2.BrakeOn || rep2.Staging.Err == "" {
		t.Fatalf("missing staging dir should skip with error without braking, got %+v", rep2)
	}

	// 3. Low media library volume (2 GB < 10 GB floor) also engages brake so imports cannot fail on full NAS
	freeSpaceFn = func(path string) (float64, error) {
		if path == mediaDir {
			return 2.0, nil
		}
		return 80.0, nil
	}
	rep3 := CheckDiskFloor(cfgDir, stageDir, mediaDir, 10.0)
	if !rep3.BrakeOn || rep3.Trigger != "media" || rep3.Media == nil || !rep3.Media.Below {
		t.Fatalf("media low space should engage brake with trigger=media, got %+v", rep3)
	}
}

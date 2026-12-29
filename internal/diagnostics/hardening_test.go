package diagnostics

import (
	"errors"
	"testing"
)

func TestCheckDiskFloorMinFreeGBNotOverwrittenWhenConfigFails(t *testing.T) {
	cfgDir := t.TempDir()
	stageDir := t.TempDir()
	mediaDir := t.TempDir()

	origFn := freeSpaceFn
	t.Cleanup(func() { freeSpaceFn = origFn })
	freeSpaceFn = func(path string) (float64, error) {
		switch path {
		case cfgDir:
			return 0, errors.New("config statfs failed")
		case stageDir:
			return 4.0, nil
		case mediaDir:
			return 500.0, nil
		default:
			return 100.0, nil
		}
	}

	rep := CheckDiskFloor(cfgDir, stageDir, mediaDir, 10.0)
	if !rep.BrakeOn || rep.Trigger != "staging" {
		t.Fatalf("expected staging brake on, got %+v", rep)
	}
	if rep.MinFreeGB != 4.0 {
		t.Fatalf("expected MinFreeGB=4.0 (lowest healthy volume), got %.1f", rep.MinFreeGB)
	}
}

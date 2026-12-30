package diagnostics

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestDoctorBrakeCheckCoversStagingAndMediaDrives(t *testing.T) {
	dir, stagingDir, mediaDir := t.TempDir(), t.TempDir(), t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	orig := freeSpaceFn
	defer func() { freeSpaceFn = orig }()

	for _, tc := range []struct{ low, status string }{
		{"", "ok"}, {dir, "error"}, {stagingDir, "error"}, {mediaDir, "error"},
	} {
		freeSpaceFn = func(p string) (float64, error) {
			if p == tc.low {
				return 4, nil
			}
			return 200, nil
		}
		rep := RunDoctorWithPaths(context.Background(), dbm, dir, stagingDir, mediaDir, 10)
		if rep.LowDiskBrakeOn != (tc.low != "") {
			t.Fatalf("low drive %q: LowDiskBrakeOn = %v", tc.low, rep.LowDiskBrakeOn)
		}
		for _, c := range rep.Checks {
			if c.Name == "Low-Disk Safety Brake" && (c.Status != tc.status || !strings.Contains(c.Detail, tc.low)) {
				t.Fatalf("low drive %q: %+v, want %s naming the drive", tc.low, c, tc.status)
			}
		}
	}
}

package diagnostics

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

// A share that stops answering while its links are resolved must not stall Doctor, and repeated
// Doctor calls must not add more blocked lookups.
func TestDoctorReturnsWhenStagingShareStopsAnswering(t *testing.T) {
	dir, stagingDir, mediaDir := t.TempDir(), t.TempDir(), t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	origResolve, origTimeout := resolveSymlinksFn, volumeProbeTimeout
	release := make(chan struct{})
	var stuck atomic.Int32
	defer func() {
		close(release)
		resolveSymlinksFn, volumeProbeTimeout = origResolve, origTimeout
	}()
	volumeProbeTimeout = 100 * time.Millisecond
	resolveSymlinksFn = func(p string) (string, error) {
		if p == stagingDir {
			stuck.Add(1)
			<-release
		}
		return p, nil
	}

	for i := 0; i < 2; i++ {
		done := make(chan DoctorReport, 1)
		go func() { done <- RunDoctorWithPaths(context.Background(), dbm, dir, stagingDir, mediaDir, 0.001) }()
		select {
		case rep := <-done:
			found := false
			for _, c := range rep.Checks {
				if c.Name == "Staging / Library Folder Separation" {
					found = true
					if c.Status != "warn" {
						t.Fatalf("unanswered folder check = %+v, want warn", c)
					}
				}
			}
			if !found {
				t.Fatal("folder separation check is missing")
			}
		case <-time.After(20 * time.Second):
			t.Fatal("Doctor is still blocked on the unresponsive share")
		}
	}
	if n := stuck.Load(); n != 1 {
		t.Fatalf("blocked lookups = %d, want 1", n)
	}

	// Nested folders are still reported from the paths alone.
	if c := checkStagingMediaOverlap(stagingDir, filepath.Join(stagingDir, "library")); c == nil || c.Status != "error" {
		t.Fatalf("nested folders on an unresponsive share = %+v, want error", c)
	}
}

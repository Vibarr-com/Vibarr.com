package downloads

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// lateMountHarness queues one paused job with a download record, then restarts Vibarr while the
// drive with the Staging folder is away. mount brings the drive back; its files are hours old.
func lateMountHarness(t *testing.T) (h *nativeHarness, id string, mount func()) {
	t.Helper()
	srv := nntptest.New()
	srv.AddSet("rel", plainSet(1, 8))
	srv.AddSet("other", plainSet(1, 8))
	h = newNativeHarness(t, srv, 1)
	h.svc.native.PauseAll(true)
	id = h.submit("rel", "Example.Release", "")
	h.addDownloadRow(id, "grabbed")
	h.svc.Close()
	h.waitIdle()

	away := h.staging + ".away"
	if err := os.Rename(h.staging, away); err != nil {
		t.Fatal(err)
	}
	mount = func() {
		t.Helper()
		if err := os.RemoveAll(h.staging); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(away, h.staging); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-5 * time.Hour)
		for _, ext := range []string{".json", ".nzb"} {
			if err := os.Chtimes(filepath.Join(h.stateDir(), id+ext), old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	h.boot()
	return h, id, mount
}

func (h *nativeHarness) addDownloadRow(extID, state string) {
	h.t.Helper()
	if _, err := h.dbm.Main.Exec("INSERT INTO downloads (client_id, release_title, protocol, external_id, state, created_at, updated_at) VALUES (?, 'Example.Release', 'usenet', ?, ?, '', '')",
		h.cred.ID, extID, state); err != nil {
		h.t.Fatal(err)
	}
}

func (h *nativeHarness) savedJob(id string) bool {
	for _, ext := range []string{".json", ".nzb"} {
		if _, err := os.Stat(filepath.Join(h.stateDir(), id+ext)); err != nil {
			return false
		}
	}
	return true
}

func (h *nativeHarness) queued(id string) (n int) {
	for _, it := range h.svc.native.PollQueue(0) {
		if it.ExternalID == id {
			n++
		}
	}
	return n
}

func TestSavedQueueIsLoadedWhenTheStagingDriveMountsLate(t *testing.T) {
	h, id, mount := lateMountHarness(t)
	h.svc.RestoreNativeQueue(context.Background())
	if h.queued(id) != 0 {
		t.Fatal("the job was listed while its drive was away")
	}
	mount()
	if n := h.queued(id); n != 1 {
		t.Fatalf("the saved job is listed %d times after the drive came back, want 1", n)
	}
	if !h.savedJob(id) {
		t.Fatal("the saved job was deleted")
	}
}

// The drive is mounted over an empty folder that Vibarr already used for another download.
func TestSavedQueueSurvivesAMountOverAFolderInUse(t *testing.T) {
	h, id, mount := lateMountHarness(t)
	if err := os.MkdirAll(h.staging, 0o755); err != nil {
		t.Fatal(err)
	}
	h.svc.native.PauseAll(true)
	other := h.submit("other", "Other.Release", "")
	if n := h.queued(other); n != 1 {
		t.Fatalf("the new job is listed %d times, want 1", n)
	}
	mount()
	h.svc.native.sweep(context.Background())
	if !h.savedJob(id) {
		t.Fatal("the clean-up deleted the saved job of a download that is still expected")
	}
	if n := h.queued(id); n != 1 {
		t.Fatalf("the saved job is listed %d times, want 1", n)
	}
	if n := h.queued(other); n != 1 {
		t.Fatalf("the new job is listed %d times, want 1", n)
	}
}

// Saved jobs no download waits for are still cleaned up.
func TestSweepStillRemovesSavedJobsNobodyWaitsFor(t *testing.T) {
	h, id, mount := lateMountHarness(t)
	if _, err := h.dbm.Main.Exec("UPDATE downloads SET state = 'failed'"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(h.stateDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	h.svc.RestoreNativeQueue(context.Background())
	mount()
	h.svc.native.sweep(context.Background())
	if h.savedJob(id) {
		t.Fatal("a saved job nobody waits for was kept")
	}
}

package downloads

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// useStagingSetting makes the engine read its Staging folder from Settings, as in production.
func (h *nativeHarness) useStagingSetting(dir string) {
	h.t.Helper()
	raw, _ := json.Marshal(dir)
	if _, err := h.dbm.Main.Exec(
		"INSERT OR REPLACE INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'staging_dir', ?, '2026-01-01T00:00:00Z')",
		string(raw)); err != nil {
		h.t.Fatal(err)
	}
	h.staging = dir
}

// newStagingSettingHarness queues one paused job in the first Staging folder and returns its ID
// and folder. The engine follows the Staging folder in Settings.
func newStagingSettingHarness(t *testing.T) (h *nativeHarness, id, jobDir string) {
	t.Helper()
	srv := nntptest.New()
	srv.AddSet("rel", plainSet(1, 8))
	h = newNativeHarness(t, srv, 1)
	h.useStagingSetting(h.staging)
	h.svc.SetNativeStagingDir("")
	h.svc.native.PauseAll(true)
	id = h.submit("rel", "Example.Release", "")
	h.svc.native.mu.Lock()
	jobDir = h.svc.native.queue[0].OutputDir
	h.svc.native.mu.Unlock()
	if jobFolderOwner(jobDir) != id {
		t.Fatalf("job folder %s is not tagged with %s", jobDir, id)
	}
	return h, id, jobDir
}

func TestNativeUsenetRemoveDeletesFilesAfterStagingChange(t *testing.T) {
	h, id, jobDir := newStagingSettingHarness(t)
	h.useStagingSetting(filepath.Join(t.TempDir(), "new"))

	if err := h.svc.native.Remove(id, true); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Lstat(jobDir); !os.IsNotExist(err) {
		t.Fatalf("the job folder in the old Staging folder is still there (err=%v)", err)
	}
}

func TestNativeUsenetRemoveReportsFolderItMayNotDelete(t *testing.T) {
	h, id, jobDir := newStagingSettingHarness(t)
	h.useStagingSetting(filepath.Join(t.TempDir(), "new"))
	removeJobMarker(jobDir)

	if err := h.svc.native.Remove(id, true); err == nil {
		t.Fatal("Remove reported success although the files were kept")
	}
	if _, err := os.Lstat(jobDir); err != nil {
		t.Fatalf("a folder without the downloader's tag was deleted: %v", err)
	}
}

func TestNativeUsenetQueueSurvivesStagingChangeAndRestart(t *testing.T) {
	h, id, jobDir := newStagingSettingHarness(t)
	oldState := h.stateDir()
	h.useStagingSetting(filepath.Join(t.TempDir(), "new"))

	h.svc.Close()
	h.boot()
	h.svc.SetNativeStagingDir("")

	if h.queueItem(id) == nil {
		t.Fatal("the queued job is gone after changing the Staging folder and restarting")
	}
	if left, _ := os.ReadDir(oldState); len(left) != 0 {
		t.Errorf("%d state files were left in the old Staging folder", len(left))
	}
	if err := h.svc.native.Remove(id, true); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Lstat(jobDir); !os.IsNotExist(err) {
		t.Errorf("the job folder is still there (err=%v)", err)
	}
}

func TestNativeUsenetStateStaysPutWhenNewStagingIsUnusable(t *testing.T) {
	h, id, _ := newStagingSettingHarness(t)
	oldState := h.stateDir()
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.useStagingSetting(filepath.Join(blocker, "staging"))
	if got := h.svc.native.stateDir(context.Background()); got != oldState {
		t.Errorf("state folder = %s, want the old one %s", got, oldState)
	}

	// A read that fails must not be mistaken for a change back to the default folder.
	h.useStagingSetting(filepath.Dir(oldState))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := h.svc.native.stateDir(ctx); got != oldState {
		t.Errorf("state folder after a failed settings read = %s, want %s", got, oldState)
	}
	for _, ext := range []string{".json", ".nzb"} {
		if _, err := os.Stat(filepath.Join(oldState, id+ext)); err != nil {
			t.Errorf("saved job file %s: %v", ext, err)
		}
	}
}

func TestNativeUsenetRemoveRunningJobAfterStagingChange(t *testing.T) {
	h, id, jobDir := newStagingSettingHarness(t)
	h.srv.BodyDelay = 50 * time.Millisecond
	h.svc.native.mu.Lock()
	job := h.svc.native.queue[0]
	h.svc.native.mu.Unlock()
	h.svc.native.PauseAll(false)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		job.mu.Lock()
		running := job.cancelRun != nil
		job.mu.Unlock()
		if running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the job never started")
		}
	}
	h.useStagingSetting(filepath.Join(t.TempDir(), "new"))

	if err := h.svc.native.Remove(id, true); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	h.svc.Close()
	if _, err := os.Lstat(jobDir); !os.IsNotExist(err) {
		t.Fatalf("the job folder in the old Staging folder is still there (err=%v)", err)
	}
}

func TestNativeUsenetQueueSurvivesSameStagingUnderAnotherPath(t *testing.T) {
	h, id, _ := newStagingSettingHarness(t)
	oldState := h.stateDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Dir(oldState), link); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	h.useStagingSetting(link)
	h.svc.native.stateDir(context.Background())

	for _, ext := range []string{".json", ".nzb"} {
		if _, err := os.Stat(filepath.Join(oldState, id+ext)); err != nil {
			t.Errorf("saved job file %s: %v", ext, err)
		}
	}
}

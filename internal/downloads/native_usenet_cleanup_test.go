package downloads

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

func age(t *testing.T, path string, by time.Duration) {
	t.Helper()
	old := time.Now().Add(-by)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

func taggedFolder(t *testing.T, staging, name, id string) string {
	t.Helper()
	dir := filepath.Join(staging, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "payload.part"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	if id != "" {
		writeJobMarker(dir, id)
	}
	return dir
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// The sweeper removes only what the downloader itself left behind and nothing else.
func TestNativeUsenetSweeperOnlyRemovesItsOwnOldLeftovers(t *testing.T) {
	srv := nntptest.New()
	files := plainSet(1, 4)
	srv.AddSet("rel", files)
	h := newNativeHarness(t, srv, 2)
	h.svc.native.PauseAll(true)
	liveID := h.submit("rel", "Live.Job", "")
	liveDir := h.outputDir(liveID)
	st := h.stagingAndState(t)

	oldOrphan := taggedFolder(t, st.staging, "Old.Orphan-aaaaaa", "vibarr_nzb_aaaaaaaaaaaa")
	youngOrphan := taggedFolder(t, st.staging, "Young.Orphan-bbbbbb", "vibarr_nzb_bbbbbbbbbbbb")
	untagged := taggedFolder(t, st.staging, "Someone.Elses.Folder", "")
	awaited := taggedFolder(t, st.staging, "Awaiting.Import-cccccc", "vibarr_nzb_cccccccccccc")
	outside := taggedFolder(t, t.TempDir(), "Outside", "vibarr_nzb_dddddddddddd")
	link := filepath.Join(st.staging, "Link.To.Outside-dddddd")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := h.dbm.Main.Exec(
		"INSERT INTO downloads (release_title, external_id, state, created_at, updated_at) VALUES ('Awaiting.Import', 'vibarr_nzb_cccccccccccc', 'completed', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}

	stateFiles := map[string]bool{ // name -> expected to survive
		"vibarr_nzb_eeeeeeeeeeee.json.tmp": false,
		"vibarr_nzb_ffffffffffff.nzb":      false,
		"vibarr_nzb_gggggggggggg.json":     false,
		"vibarr_nzb_hhhhhhhhhhhh.nzb.tmp":  true, // young
		"notes.txt":                        true, // not a downloader file
		nativeEngineStateFile:              true,
		liveID + ".json":                   true,
		liveID + ".nzb":                    true,
	}
	for name := range stateFiles {
		p := filepath.Join(st.state, name)
		if !exists(p) {
			if err := os.WriteFile(p, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if name != "vibarr_nzb_hhhhhhhhhhhh.nzb.tmp" {
			age(t, p, 3*time.Hour)
		}
	}
	for _, dir := range []string{oldOrphan, untagged, awaited, outside, liveDir} {
		age(t, dir, 3*time.Hour)
	}

	h.svc.native.sweep(context.Background())

	for path, want := range map[string]bool{
		oldOrphan: false, youngOrphan: true, untagged: true, awaited: true, outside: true, link: true, liveDir: true,
		filepath.Join(outside, "payload.part"): true,
	} {
		if exists(path) != want {
			t.Errorf("%s: exists=%v, want %v", filepath.Base(path), exists(path), want)
		}
	}
	for name, want := range stateFiles {
		if got := exists(filepath.Join(st.state, name)); got != want {
			t.Errorf("state file %s: exists=%v, want %v", name, got, want)
		}
	}
}

type harnessDirs struct{ staging, state string }

func (h *nativeHarness) stagingAndState(t *testing.T) harnessDirs {
	t.Helper()
	if err := os.MkdirAll(h.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	return harnessDirs{staging: h.staging, state: h.stateDir()}
}

func countEntries(t *testing.T, dir string) (files int, bytes int64) {
	t.Helper()
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == dir {
			return nil
		}
		files++
		if info, ierr := d.Info(); ierr == nil && !d.IsDir() {
			bytes += info.Size()
		}
		return nil
	})
	return files, bytes
}

// Removing jobs, at whatever moment, leaves neither state files nor Staging folders behind.
func TestNativeUsenetRemoveLeavesNothingBehind(t *testing.T) {
	cycles := 120
	if os.Getenv("VIBARR_USENET_STRESS") != "" {
		cycles = 3000
	}
	srv := nntptest.New()
	files := plainSet(3, 8)
	srv.AddSet("rel", files)
	srv.BodyDelay = time.Millisecond
	h := newNativeHarness(t, srv, 4)
	h.tune = func(tn *nativeTuning) { tn.checkpointEvery = 2 * time.Millisecond }
	h.reboot()

	var wg sync.WaitGroup
	for i := 0; i < cycles; i++ {
		id := h.submit("rel", "Cycle.Job", "")
		wait := time.Duration(i%7) * time.Millisecond // some removed while queued, some mid-download
		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(wait)
			if err := h.svc.native.Remove(id, true); err != nil {
				t.Errorf("remove %s: %v", id, err)
			}
		}()
		if i%16 == 15 {
			wg.Wait()
		}
	}
	wg.Wait()
	h.reboot() // waits for the engine to go quiet

	if n, _ := countEntries(t, h.staging); n > 2 { // the state folder and its settings file at most
		var left []string
		_ = filepath.WalkDir(h.staging, func(p string, d os.DirEntry, err error) error {
			left = append(left, p)
			return nil
		})
		t.Fatalf("%d add/remove cycles left %d entries in Staging: %v", cycles, n, left)
	}
}

// Removing a job but keeping its files hands the folder over to the user for good.
func TestNativeUsenetRemoveKeepingFilesUntagsTheFolder(t *testing.T) {
	srv := nntptest.New()
	files := plainSet(2, 4)
	srv.AddSet("rel", files)
	h := newNativeHarness(t, srv, 2)
	id := h.submit("rel", "Keep.Files", "")
	h.waitCompleted(id, 10*time.Second)
	dir := h.outputDir(id)
	if err := h.svc.native.Remove(id, false); err != nil {
		t.Fatal(err)
	}
	if jobFolderOwner(dir) != "" {
		t.Fatal("folder is still tagged as the downloader's after the user kept its files")
	}
	age(t, dir, 3*time.Hour)
	h.svc.native.sweep(context.Background())
	assertFilesIdentical(t, dir, files)
}

// A queued job whose Staging folder vanished is downloaded again instead of failing.
func TestNativeUsenetRecoversWhenJobFolderVanished(t *testing.T) {
	srv := nntptest.New()
	files := plainSet(2, 6)
	srv.AddSet("rel", files)
	h := newNativeHarness(t, srv, 2)
	h.svc.native.PauseAll(true)
	id := h.submit("rel", "Folder.Gone", "")
	dir := h.outputDir(id)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	h.svc.native.PauseAll(false)
	if done := h.waitCompleted(id, 10*time.Second); done.Failed {
		t.Fatalf("job failed: %s", done.FailReason)
	}
	assertFilesIdentical(t, dir, files)
}

func TestNativeUsenetDiskUsageSeparatesQueueFromLeftovers(t *testing.T) {
	srv := nntptest.New()
	files := plainSet(1, 4)
	srv.AddSet("rel", files)
	h := newNativeHarness(t, srv, 2)
	h.svc.native.PauseAll(true)
	id := h.submit("rel", "Queued.Job", "")
	if err := os.WriteFile(filepath.Join(h.outputDir(id), "x.bin.part"), make([]byte, 1000), 0o644); err != nil {
		t.Fatal(err)
	}
	taggedFolder(t, h.staging, "Orphan-aaaaaa", "vibarr_nzb_aaaaaaaaaaaa")
	taggedFolder(t, h.staging, "Not.Ours", "")

	u := h.svc.NativeDiskUsage(context.Background())
	if u.QueueJobs != 1 || u.IncompleteBytes != 1000 {
		t.Errorf("queue: %+v", u)
	}
	if u.OrphanFolders != 1 || u.OrphanBytes < 4096 {
		t.Errorf("orphans: %+v", u)
	}
	if u.StateFiles < 2 || u.StateBytes == 0 {
		t.Errorf("state: %+v", u)
	}
}

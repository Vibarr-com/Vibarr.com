package downloads

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// archiveSet builds a release shaped like a split archive with repair files: many equal volumes,
// a few repair volumes of odd sizes and two tiny text files.
func archiveSet(volumes int, volumeSize int64, segSize int) []nntptest.File {
	var files []nntptest.File
	files = append(files, nntptest.File{Name: "release.nfo", Size: 311, SegSize: segSize, Seed: 900})
	for i := 1; i <= volumes; i++ {
		files = append(files, nntptest.File{Name: fmt.Sprintf("release.part%02d.rar.bin", i), Size: volumeSize, SegSize: segSize, Seed: uint64(i)})
	}
	files = append(files,
		nntptest.File{Name: "release.sfv.txt", Size: 1500, SegSize: segSize, Seed: 901},
		nntptest.File{Name: "release.vol00+1.dat", Size: int64(segSize) + 77, SegSize: segSize, Seed: 902},
		nntptest.File{Name: "release.vol01+2.dat", Size: 3*int64(segSize) - 5, SegSize: segSize, Seed: 903},
	)
	return files
}

// Every file of a multi-file download must be byte-identical to what was posted, however often
// the download is paused, resumed, killed and restarted on the way, including a kill right after
// a resume and kills while files are being completed.
func TestNativeUsenetOutputIsByteIdenticalAfterPausesAndKills(t *testing.T) {
	volumes, interruptions := 12, 24
	if os.Getenv("VIBARR_USENET_STRESS") != "" {
		volumes, interruptions = 60, 200
	}
	files := archiveSet(volumes, 40*4096+123, 4096)
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.BodyDelay = 60 * time.Millisecond

	h := newNativeHarness(t, srv, 16)
	h.tune = func(tn *nativeTuning) { tn.checkpointEvery = 15 * time.Millisecond }
	h.reboot()
	id := h.submit("rel", "Release.2024.1080p", "")

	rng := rand.New(rand.NewSource(7))
	finished := func() bool {
		if c := h.completed(id); c != nil {
			if c.Failed {
				t.Fatalf("job failed: %s", c.FailReason)
			}
			return true
		}
		return h.queueItem(id) == nil
	}
	nap := func() { time.Sleep(time.Duration(5+rng.Intn(60)) * time.Millisecond) }
	kill := func() {
		h.crash()
		h.boot()
		h.svc.native.Restore(t.Context())
	}
	pauseResume := func() {
		if h.svc.native.PauseJob(id, true) != nil {
			return
		}
		time.Sleep(time.Duration(rng.Intn(15)) * time.Millisecond)
		_ = h.svc.native.PauseJob(id, false)
	}
	performed := 0
	for i := 0; i < interruptions && !finished(); i++ {
		performed++
		nap()
		switch i % 4 {
		case 0:
			pauseResume()
		case 1:
			kill()
		case 2:
			pauseResume()
			kill() // immediately after a resume
		case 3:
			kill()
			kill() // immediately after a restart
		}
	}
	deadline := time.Now().Add(60 * time.Second)
	for !finished() {
		if time.Now().After(deadline) {
			t.Fatalf("download never finished: %+v", h.queueItem(id))
		}
		time.Sleep(20 * time.Millisecond)
	}

	if performed < interruptions/2 {
		t.Fatalf("only %d of %d interruptions hit the download while it ran; slow the fake server down", performed, interruptions)
	}

	dir := h.outputDir(id)
	assertFilesIdentical(t, dir, files)
	if got := payloadFiles(t, dir); len(got) != len(files) {
		t.Fatalf("expected exactly the %d posted files in Staging, got %v", len(files), got)
	}
}

// A restart must never trust recorded progress that the disk does not back up.
func TestNativeUsenetResumeRechecksWhatIsOnDisk(t *testing.T) {
	const segSize = 4096
	files := []nntptest.File{
		{Name: "a.part1.bin", Size: 24 * segSize, SegSize: segSize, Seed: 1},
		{Name: "a.part2.bin", Size: 24 * segSize, SegSize: segSize, Seed: 2},
		{Name: "a.part3.bin", Size: 24 * segSize, SegSize: segSize, Seed: 3},
	}
	cases := []struct {
		name   string
		tamper func(t *testing.T, dir string)
		// refetch is the smallest and largest number of articles of the first two files that
		// may be asked for again after the restart.
		refetchMin, refetchMax int64
	}{
		{"finished file was emptied", func(t *testing.T, dir string) {
			if err := os.Truncate(filepath.Join(dir, files[0].Name), 0); err != nil {
				t.Fatal(err)
			}
		}, 24, 48},
		{"finished file is gone", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, files[0].Name)); err != nil {
				t.Fatal(err)
			}
		}, 24, 48},
		{"finished file still has its partial name", func(t *testing.T, dir string) {
			p := filepath.Join(dir, files[0].Name)
			if err := os.Rename(p, p+".part"); err != nil {
				t.Fatal(err)
			}
		}, 0, 24},
		{"partial file has a hole", func(t *testing.T, dir string) {
			fh, err := os.OpenFile(filepath.Join(dir, files[1].Name+".part"), os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer fh.Close()
			// Articles 1-8 of the second file were written before the pause; blank out the third.
			if _, err := fh.WriteAt(make([]byte, segSize), 2*segSize); err != nil {
				t.Fatal(err)
			}
		}, 1, 24},
		{"partial file is gone", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, files[1].Name+".part")); err != nil {
				t.Fatal(err)
			}
		}, 8, 24},
		{"nothing was touched", func(t *testing.T, dir string) {}, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := nntptest.New()
			srv.AddSet("rel", files)
			var gate sync.Once
			reached := make(chan struct{})
			release := make(chan struct{})
			var counting atomic.Bool
			var refetched atomic.Int64
			srv.Fault = func(set string, file, part, attempt int) nntptest.Fault {
				if counting.Load() && file < 2 && (file == 0 || part <= 8) {
					refetched.Add(1)
				}
				// Let articles 1-8 of the second file through, then hold the rest until the pause.
				if file == 1 && part > 8 && !counting.Load() {
					gate.Do(func() { close(reached) })
					<-release
				}
				return nntptest.FaultNone
			}
			h := newNativeHarness(t, srv, 1)
			id := h.submit("rel", "A.Release", "")
			select {
			case <-reached:
			case <-time.After(10 * time.Second):
				t.Fatal("download never reached the second file")
			}
			if err := h.svc.native.PauseJob(id, true); err != nil {
				t.Fatal(err)
			}
			close(release)
			h.reboot()
			dir := h.outputDir(id)

			tc.tamper(t, dir)
			counting.Store(true)
			h.svc.native.Restore(t.Context())
			if err := h.svc.native.PauseJob(id, false); err != nil {
				t.Fatal(err)
			}
			if done := h.waitCompleted(id, 20*time.Second); done.Failed {
				t.Fatalf("job failed: %s", done.FailReason)
			}
			assertFilesIdentical(t, dir, files)
			if got := payloadFiles(t, dir); len(got) != len(files) {
				t.Fatalf("expected exactly the %d posted files, got %v", len(files), got)
			}
			if n := refetched.Load(); n < tc.refetchMin || n > tc.refetchMax {
				t.Fatalf("%d already-downloaded articles were fetched again, want %d..%d", n, tc.refetchMin, tc.refetchMax)
			}
		})
	}
}

// Two NZB entries must never end up as one file, whatever names their yEnc headers carry.
// A file can be completed and renamed a moment before a crash, after the last saved progress.
// The next run must recognise it, keep the articles it can prove are intact and fetch the rest.
func TestNativeUsenetFileFinishedJustBeforeCrashIsCheckedNotRefetched(t *testing.T) {
	const segSize = 4096
	files := []nntptest.File{
		{Name: "a.part1.bin", Size: 24 * segSize, SegSize: segSize, Seed: 1},
		{Name: "a.part2.bin", Size: 24 * segSize, SegSize: segSize, Seed: 2},
	}
	srv := nntptest.New()
	srv.AddSet("rel", files)
	var h *nativeHarness
	var saved map[string][]byte
	var saveOnce, gate sync.Once
	reached := make(chan struct{})
	release := make(chan struct{})
	var counting atomic.Bool
	var refetched atomic.Int64
	srv.Fault = func(set string, file, part, attempt int) nntptest.Fault {
		if counting.Load() {
			if file == 0 {
				refetched.Add(1)
			}
			return nntptest.FaultNone
		}
		if file == 0 && part == 13 {
			// Twelve articles of the first file are on disk: this is the last progress saved.
			saveOnce.Do(func() {
				h.svc.native.mu.Lock()
				job := h.svc.native.queue[0]
				h.svc.native.mu.Unlock()
				h.svc.native.persistJob(context.Background(), job, nil)
				saved = h.snapshotState()
			})
		}
		if file == 1 && part > 4 {
			gate.Do(func() { close(reached) })
			<-release
		}
		return nntptest.FaultNone
	}
	h = newNativeHarness(t, srv, 1)
	id := h.submit("rel", "A.Release", "")
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("download never reached the second file")
	}
	dir := h.outputDir(id)
	if _, err := os.Stat(filepath.Join(dir, files[0].Name)); err != nil {
		t.Fatalf("first file should carry its final name by now: %v", err)
	}
	h.svc.Close()
	close(release)
	h.waitIdle()
	h.restoreState(saved)

	counting.Store(true)
	h.boot()
	h.svc.native.Restore(t.Context())
	if done := h.waitCompleted(id, 20*time.Second); done.Failed {
		t.Fatalf("job failed: %s", done.FailReason)
	}
	assertFilesIdentical(t, dir, files)
	if got := payloadFiles(t, dir); len(got) != len(files) {
		t.Fatalf("expected exactly the %d posted files, got %v", len(files), got)
	}
	if n := refetched.Load(); n != 12 {
		t.Fatalf("%d articles of the finished file were fetched again, want the 12 that were not saved", n)
	}
}

func TestNativeUsenetKeepsEveryFileWhenHeaderNamesCollide(t *testing.T) {
	const segSize = 4096
	cases := []struct {
		name  string
		files []nntptest.File
		// want maps each posted file (by index) to the name it must have in Staging.
		want    []string
		wantAny [][]string
	}{
		{
			name: "two entries carry the same header name",
			files: []nntptest.File{
				{Name: "movie.part05.bin", Subject: "movie.part05.bin", Size: 9 * segSize, SegSize: segSize, Seed: 5},
				{Name: "movie.part05.bin", Subject: "movie.part06.bin", Size: 9 * segSize, SegSize: segSize, Seed: 6},
				{Name: "movie.part07.bin", Subject: "movie.part07.bin", Size: 9 * segSize, SegSize: segSize, Seed: 7},
			},
			want: []string{"movie.part05.bin", "movie.part06.bin", "movie.part07.bin"},
		},
		{
			name: "a header name equals a later entry's NZB name",
			files: []nntptest.File{
				{Name: "b.bin", Subject: "a.bin", Size: 5 * segSize, SegSize: segSize, Seed: 11},
				{Name: "b.bin", Subject: "b.bin", Size: 7 * segSize, SegSize: segSize, Seed: 12},
			},
			want: []string{"a.bin", "b.bin"},
		},
		{
			name: "a header name equals the NZB name of an entry whose own header says otherwise",
			files: []nntptest.File{
				{Name: "real-one.bin", Subject: "x1", Size: 5 * segSize, SegSize: segSize, Seed: 21},
				{Name: "x1", Subject: "x2", Size: 7 * segSize, SegSize: segSize, Seed: 22},
			},
			want: []string{"real-one.bin", "x1"},
		},
		{
			name: "header names differ only in letter case",
			files: []nntptest.File{
				{Name: "Clip.BIN", Subject: "s1", Size: 5 * segSize, SegSize: segSize, Seed: 31},
				{Name: "clip.bin", Subject: "s2", Size: 7 * segSize, SegSize: segSize, Seed: 32},
			},
			// Either worker may claim the case-insensitive yEnc name first; the other keeps its NZB subject.
			wantAny: [][]string{
				{"Clip.BIN", "s2"},
				{"s1", "clip.bin"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := nntptest.New()
			srv.AddSet("rel", tc.files)
			h := newNativeHarness(t, srv, 4)
			id := h.submit("rel", "Colliding.Names", "")
			if done := h.waitCompleted(id, 20*time.Second); done.Failed {
				t.Fatalf("job failed: %s", done.FailReason)
			}
			dir := h.outputDir(id)
			choices := tc.wantAny
			if len(choices) == 0 {
				choices = [][]string{tc.want}
			}
			var lastErr error
			matched := false
			for _, want := range choices {
				ok := true
				for i := range tc.files {
					f := &tc.files[i]
					p := filepath.Join(dir, want[i])
					st, err := os.Stat(p)
					if err != nil {
						lastErr = err
						ok = false
						break
					}
					if st.Size() != f.Size || sha256File(t, p) != sha256Fake(t, f) {
						lastErr = os.ErrInvalid
						ok = false
						break
					}
				}
				if ok {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("entries should be in Staging matching %v (have %v): %v", choices, payloadFiles(t, dir), lastErr)
			}
			if got := payloadFiles(t, dir); len(got) != len(tc.files) {
				t.Fatalf("expected %d files, got %v", len(tc.files), got)
			}
		})
	}
}

// A file with an article missing is reported as needing repair instead of passing as healthy.
func TestNativeUsenetReportsDamagedFiles(t *testing.T) {
	const segSize = 4096
	files := []nntptest.File{
		{Name: "v.part1.bin", Size: 10 * segSize, SegSize: segSize, Seed: 1},
		{Name: "v.part2.bin", Size: 10 * segSize, SegSize: segSize, Seed: 2},
		{Name: "v.vol0+4.par2", Size: 6 * segSize, SegSize: segSize, Seed: 3},
	}
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.Fault = func(set string, file, part, attempt int) nntptest.Fault {
		if file == 1 && part == 4 {
			return nntptest.FaultMissing
		}
		return nntptest.FaultNone
	}
	h := newNativeHarness(t, srv, 4)
	id := h.submit("rel", "Damaged.Release", "")
	done := h.waitCompleted(id, 20*time.Second)
	if !done.Failed || !strings.Contains(done.FailReason, "1/26 missing articles") {
		t.Fatalf("a release with a hole and no usable repair set must not complete as healthy: %+v", done)
	}
}

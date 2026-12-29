package downloads

import (
	"context"
	"math/rand"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// Every control (pause, resume, remove, priority, reorder, speed limit, status polls, sweeps)
// may be used from many goroutines at once on many jobs. Afterwards every surviving job is
// byte-identical, and shutting down leaves no goroutine and no socket behind.
func TestNativeUsenetConcurrentControlsLeaveNothingRunning(t *testing.T) {
	duration, jobs := 2*time.Second, 10
	if os.Getenv("VIBARR_USENET_STRESS") != "" {
		duration, jobs = 3*time.Minute, 40
	}
	files := plainSet(4, 30)
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.BodyDelay = time.Millisecond

	h := newNativeHarness(t, srv, 6)
	h.tune = func(tn *nativeTuning) {
		tn.checkpointEvery = 5 * time.Millisecond
		tn.sweepEvery = 20 * time.Millisecond
	}
	h.reboot()
	before := runtime.NumGoroutine()

	var mu sync.Mutex
	var ids []string
	removed := map[string]bool{}
	add := func() {
		id := h.submit("rel", "Busy.Job", "")
		mu.Lock()
		ids = append(ids, id)
		mu.Unlock()
	}
	for i := 0; i < jobs; i++ {
		add()
	}
	pick := func(rng *rand.Rand) string {
		mu.Lock()
		defer mu.Unlock()
		return ids[rng.Intn(len(ids))]
	}

	eng := h.svc.native
	stop := time.Now().Add(duration)
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			for time.Now().Before(stop) {
				id := pick(rng)
				switch rng.Intn(12) {
				case 0:
					_ = eng.PauseJob(id, true)
				case 1, 2:
					_ = eng.PauseJob(id, false)
				case 3:
					_ = eng.SetPriority(id, []string{"force", "high", "normal", "low"}[rng.Intn(4)])
				case 4:
					_ = eng.Reorder(id, []string{"top", "up", "down", "bottom"}[rng.Intn(4)])
				case 5:
					eng.SetSpeedLimitBps(int64(rng.Intn(3)) * (4 << 20))
				case 6:
					eng.PollQueue(0)
					eng.PollCompleted(0)
				case 7:
					eng.PauseAll(rng.Intn(2) == 0)
				case 8:
					eng.DiskUsage(context.Background())
				case 9:
					eng.sweep(context.Background())
				case 10:
					if rng.Intn(4) == 0 && eng.Remove(id, true) == nil {
						mu.Lock()
						removed[id] = true
						mu.Unlock()
						add()
					}
				}
				time.Sleep(time.Duration(rng.Intn(300)) * time.Microsecond)
			}
		}(int64(w + 1))
	}
	wg.Wait()

	eng.SetSpeedLimitBps(0)
	eng.PauseAll(false)
	for _, id := range ids {
		if !removed[id] {
			_ = eng.PauseJob(id, false)
		}
	}
	deadline := time.Now().Add(2 * time.Minute)
	for _, id := range ids {
		if removed[id] {
			continue
		}
		for h.completed(id) == nil {
			if time.Now().After(deadline) {
				t.Fatalf("job %s never finished: %+v", id, h.queueItem(id))
			}
			time.Sleep(5 * time.Millisecond)
		}
		if done := h.completed(id); done.Failed {
			t.Fatalf("job %s failed: %s", id, done.FailReason)
		}
		assertFilesIdentical(t, h.outputDir(id), files)
	}
	if peak := srv.Stats().PeakTransfers; peak > 6 {
		t.Fatalf("6 connections configured, saw %d transfers at once", peak)
	}

	h.svc.Close()
	h.waitIdle()
	settle := time.Now().Add(10 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(settle) {
		time.Sleep(20 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		buf := make([]byte, 1<<16)
		t.Fatalf("goroutines before %d, after shutdown %d\n%s", before, after, buf[:runtime.Stack(buf, true)])
	}
	t.Logf("jobs finished %d, removed %d, sockets opened %d, goroutines before/after %d/%d",
		len(ids)-len(removed), len(removed), srv.Stats().TotalConns, before, runtime.NumGoroutine())
}

// A duplicated part line and missing size attributes in the NZB do not hurt a healthy release.
func TestNativeUsenetHandlesSloppyNZB(t *testing.T) {
	files := []nntptest.File{
		{Name: "movie.mkv", Size: 20*4096 + 5, SegSize: 4096, Seed: 3, OmitNZBBytes: true},
		{Name: "movie.nfo", Size: 900, SegSize: 4096, Seed: 4},
	}
	srv := nntptest.New()
	srv.AddSet("rel", files)
	h := newNativeHarness(t, srv, 4)
	nzb := string(srv.NZB("rel", ""))
	first := `<segment number="3">` + nntptest.MessageID("rel", 0, 3) + `</segment>`
	id, err := h.svc.native.Submit(context.Background(), h.cred, "Sloppy.NZB", []byte(replaceOnce(t, nzb, first, first+"\n"+first)))
	if err != nil {
		t.Fatal(err)
	}
	if done := h.waitCompleted(id, 20*time.Second); done.Failed {
		t.Fatalf("job failed: %s", done.FailReason)
	}
	assertFilesIdentical(t, h.outputDir(id), files)
}

func replaceOnce(t *testing.T, s, old, new string) string {
	t.Helper()
	for i := 0; i+len(old) <= len(s); i++ {
		if s[i:i+len(old)] == old {
			return s[:i] + new + s[i+len(old):]
		}
	}
	t.Fatalf("%q not found in NZB", old)
	return ""
}

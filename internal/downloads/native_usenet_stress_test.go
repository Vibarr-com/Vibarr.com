package downloads

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// settledGoroutines waits for the goroutine count to stop falling and returns it.
func settledGoroutines() int {
	last := runtime.NumGoroutine()
	for i := 0; i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
		now := runtime.NumGoroutine()
		if now >= last && i > 10 {
			return now
		}
		last = now
	}
	return last
}

func heapInUse() uint64 {
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapInuse
}

// A release of 50,000 articles must finish without the engine's memory or goroutines growing with it.
func TestNativeUsenetFiftyThousandArticles(t *testing.T) {
	srv := nntptest.New()
	files := []nntptest.File{{Name: "Huge.Release.2160p.mkv", Size: 50000 * 128, SegSize: 128, Seed: 7, Prefix: mkvMagic}}
	srv.AddSet("huge", files)
	h := newNativeHarness(t, srv, 8)
	baseG := settledGoroutines()
	baseHeap := heapInUse()
	start := time.Now()
	id := h.submit("huge", "Huge.Release.2160p.WEB-DL", "")
	peakG := 0
	stop := make(chan struct{})
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				if g := runtime.NumGoroutine(); g > peakG {
					peakG = g
				}
			}
		}
	}()
	done := h.waitCompleted(id, 4*time.Minute)
	close(stop)
	<-sampled
	if done.Failed {
		t.Fatalf("job failed: %s", done.FailReason)
	}
	t.Logf("50,000 articles in %s, peak goroutines %d (base %d), bodies served %d", time.Since(start).Round(time.Millisecond), peakG, baseG, srv.Stats().Bodies)
	assertFilesIdentical(t, h.outputDir(id), files)
	if got := srv.Stats().Bodies; got > 50000+50 {
		t.Fatalf("server answered %d BODY requests for 50,000 articles", got)
	}
	if peakG > baseG+64 {
		t.Fatalf("goroutines grew from %d to %d while downloading", baseG, peakG)
	}
	h.waitIdle()
	if g := settledGoroutines(); g > baseG+4 {
		t.Fatalf("goroutines did not return to baseline: %d, was %d", g, baseG)
	}
	if grown := int64(heapInUse()) - int64(baseHeap); grown > 96<<20 {
		t.Fatalf("heap grew by %d MiB after the job finished", grown>>20)
	}
}

// A release made of very many one-article files finishes and leaves no goroutines behind.
func TestNativeUsenetManySmallFiles(t *testing.T) {
	srv := nntptest.New()
	var files []nntptest.File
	for i := 0; i < 1200; i++ {
		files = append(files, nntptest.File{Name: fmt.Sprintf("part.%04d.bin", i), Size: 700, SegSize: 1024, Seed: uint64(i + 1)})
	}
	srv.AddSet("small", files)
	h := newNativeHarness(t, srv, 8)
	baseG := settledGoroutines()
	start := time.Now()
	id := h.submit("small", "Many.Small.Files", "")
	done := h.waitCompleted(id, 2*time.Minute)
	t.Logf("1,200 files in %s, failed=%v reason=%q", time.Since(start).Round(time.Millisecond), done.Failed, done.FailReason)
	if got := srv.Stats().Bodies; got > int64(len(files))+50 {
		t.Fatalf("server answered %d BODY requests for %d articles", got, len(files))
	}
	h.waitIdle()
	if g := settledGoroutines(); g > baseG+4 {
		t.Fatalf("goroutines did not return to baseline: %d, was %d", g, baseG)
	}
}

// An NZB that lists every article twice downloads each article once and yields the same file.
func TestNativeUsenetDuplicateSegmentsAreFetchedOnce(t *testing.T) {
	srv := nntptest.New()
	files := []nntptest.File{{Name: "Dup.Movie.1080p.mkv", Size: 200 << 10, SegSize: 4 << 10, Seed: 3, Prefix: mkvMagic}}
	srv.AddSet("dup", files)
	h := newNativeHarness(t, srv, 4)
	nzb := h.srv.NZB("dup", "")
	re := regexp.MustCompile(`(?m)^(\s*<segment [^\n]*</segment>)\n`)
	doubled := re.ReplaceAll(nzb, []byte("$1\n$1\n"))
	if bytes.Equal(doubled, nzb) {
		t.Fatal("test NZB was not changed")
	}
	id, err := h.svc.native.Submit(context.Background(), h.cred, "Dup.Movie.1080p.WEB-DL", doubled)
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	done := h.waitCompleted(id, 30*time.Second)
	if done.Failed {
		t.Fatalf("job failed: %s", done.FailReason)
	}
	assertFilesIdentical(t, h.outputDir(id), files)
	if got, want := srv.Stats().Bodies, int64(files[0].Segments()); got != want {
		t.Fatalf("server answered %d BODY requests, want %d", got, want)
	}
}

// Removing a job whose articles all hang mid-transfer frees its sockets and goroutines at once.
func TestNativeUsenetRemoveDuringStalledTransfersLeaksNothing(t *testing.T) {
	srv := nntptest.New()
	files := []nntptest.File{{Name: "Stall.Movie.1080p.mkv", Size: 400 << 10, SegSize: 4 << 10, Seed: 5, Prefix: mkvMagic}}
	srv.AddSet("stall", files)
	srv.Fault = func(set string, file, part, attempt int) nntptest.Fault { return nntptest.FaultStall }
	h := newNativeHarness(t, srv, 6)
	baseG := settledGoroutines()
	for round := 0; round < 5; round++ {
		id := h.submit("stall", fmt.Sprintf("Stall.Movie.%d.1080p.WEB-DL", round), "")
		deadline := time.Now().Add(10 * time.Second)
		for srv.Stats().CurConns < 6 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if round%2 == 0 {
			_ = h.svc.native.PauseJob(id, true)
			_ = h.svc.native.PauseJob(id, false)
		}
		start := time.Now()
		if err := h.svc.native.Remove(id, true); err != nil {
			t.Fatalf("remove: %v", err)
		}
		h.waitIdle()
		if took := time.Since(start); took > 5*time.Second {
			t.Fatalf("remove took %s", took)
		}
	}
	if g := settledGoroutines(); g > baseG+4 {
		buf := make([]byte, 1<<20)
		t.Fatalf("goroutines grew from %d to %d after removing stalled jobs\n%s", baseG, g, buf[:runtime.Stack(buf, true)])
	}
}

// A restart or a kill in the middle of a download must not fetch the finished articles again.
func TestNativeUsenetRestartDoesNotFetchFinishedArticlesAgain(t *testing.T) {
	for _, mode := range []string{"restart", "kill"} {
		t.Run(mode, func(t *testing.T) {
			srv := nntptest.New()
			const segs, conns = 400, 4
			files := []nntptest.File{{Name: "Resume.Movie.1080p.mkv", Size: segs * 2048, SegSize: 2048, Seed: 11, Prefix: mkvMagic}}
			srv.AddSet("resume", files)
			var hold atomic.Bool
			hold.Store(true)
			srv.Fault = func(set string, file, part, attempt int) nntptest.Fault {
				for part > segs/2 && hold.Load() {
					time.Sleep(2 * time.Millisecond)
				}
				return nntptest.FaultNone
			}
			h := newNativeHarness(t, srv, conns)
			h.tune = func(nt *nativeTuning) { nt.checkpointEvery = 20 * time.Millisecond }
			h.reboot()
			id := h.submit("resume", "Resume.Movie.1080p.WEB-DL", "")
			for deadline := time.Now().Add(20 * time.Second); srv.Stats().Bodies < segs/2; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("first half never arrived: %d articles", srv.Stats().Bodies)
				}
			}
			time.Sleep(100 * time.Millisecond) // let a checkpoint land
			time.AfterFunc(150*time.Millisecond, func() { hold.Store(false) })
			if mode == "kill" {
				h.crash()
				h.boot()
			} else {
				h.reboot()
			}
			h.svc.native.Restore(t.Context())
			done := h.waitCompleted(id, 30*time.Second)
			if done.Failed {
				t.Fatalf("job failed after %s: %s", mode, done.FailReason)
			}
			assertFilesIdentical(t, h.outputDir(id), files)
			if got := srv.Stats().Bodies; got > segs+2*conns {
				t.Fatalf("server answered %d BODY requests for %d articles after a %s", got, segs, mode)
			}
		})
	}
}

// A provider that keeps dropping every connection mid-transfer slows a download down but
// neither damages it nor leaves goroutines or sockets behind.
func TestNativeUsenetSurvivesConnectionsDroppedOverAndOver(t *testing.T) {
	srv := nntptest.New()
	const segs = 1500
	files := []nntptest.File{{Name: "Drops.Movie.1080p.mkv", Size: segs * 4096, SegSize: 4096, Seed: 21, Prefix: mkvMagic}}
	srv.AddSet("drops", files)
	srv.BodyDelay = time.Millisecond
	h := newProviderHarness(t, srv, 6)
	baseG := settledGoroutines()
	id := h.submit("drops", "Drops.Movie.1080p.WEB-DL", "")
	stop := make(chan struct{})
	dropped := make(chan int)
	go func() {
		n := 0
		for {
			select {
			case <-stop:
				dropped <- n
				return
			case <-time.After(35 * time.Millisecond):
				srv.DropAll()
				n++
			}
		}
	}()
	deadline := time.Now().Add(90 * time.Second)
	for h.completed(id) == nil && time.Now().Before(deadline) {
		if it := h.queueItem(id); it != nil && it.ProgressPct > 60 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(stop)
	drops := <-dropped
	done := h.waitCompleted(id, 60*time.Second)
	if done.Failed {
		t.Fatalf("job failed after %d drops: %s", drops, done.FailReason)
	}
	if drops < 5 {
		t.Fatalf("only %d drops hit the download; slow the fake server down", drops)
	}
	assertFilesIdentical(t, h.outputDir(id), files)
	h.waitIdle()
	if g := settledGoroutines(); g > baseG+4 {
		buf := make([]byte, 1<<20)
		t.Fatalf("goroutines grew from %d to %d\n%s", baseG, g, buf[:runtime.Stack(buf, true)])
	}
	t.Logf("%d drops, %d sockets opened, %d articles served for %d", drops, srv.Stats().TotalConns, srv.Stats().Bodies, segs)
}

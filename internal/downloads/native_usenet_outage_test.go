package downloads

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// When a Usenet provider goes down with several jobs queued, the engine backs off once for the
// whole queue instead of probing and pausing every remaining job back-to-back.
func TestNativeUsenetProviderOutageBacksOffEngineWide(t *testing.T) {
	files := plainSet(1, 4)
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.Fault = func(string, int, int, int) nntptest.Fault {
		return nntptest.FaultReset
	}

	h := newNativeHarness(t, srv, 2)
	h.tune = func(tn *nativeTuning) {
		tn.retryBackoff = 5 * time.Millisecond
		tn.checkpointEvery = 20 * time.Millisecond
		tn.autoResume = []time.Duration{400 * time.Millisecond}
		tn.maxProviderRetries = 2
	}
	h.reboot()

	id1 := h.submit("rel", "Outage.Job.One", "")
	id2 := h.submit("rel", "Outage.Job.Two", "")
	id3 := h.submit("rel", "Outage.Job.Three", "")

	h.waitQueue(id1, 10*time.Second, "first job paused by outage", func(it *LiveQueueItem) bool {
		return it != nil && it.State == "paused"
	})

	// Give the engine loop time to wrongly pick job 2 / job 3 if it lacks engine-wide backoff.
	time.Sleep(150 * time.Millisecond)

	it2 := h.queueItem(id2)
	it3 := h.queueItem(id3)
	if it2 == nil || it2.State != "queued" {
		t.Fatalf("second queued job should wait quietly during provider backoff, got %+v", it2)
	}
	if it3 == nil || it3.State != "queued" {
		t.Fatalf("third queued job should wait quietly during provider backoff, got %+v", it3)
	}
}

// A prolonged provider outage stops automatic retries after maxProviderRetries instead of looping
// forever, and resumes cleanly once the provider is back and the user presses Resume.
func TestNativeUsenetProviderOutageStopsEndlessRetries(t *testing.T) {
	files := plainSet(1, 4)
	srv := nntptest.New()
	srv.AddSet("rel", files)
	var down atomic.Bool
	down.Store(true)
	srv.Fault = func(string, int, int, int) nntptest.Fault {
		if down.Load() {
			return nntptest.FaultReset
		}
		return nntptest.FaultNone
	}

	h := newNativeHarness(t, srv, 2)
	h.tune = func(tn *nativeTuning) {
		tn.retryBackoff = 5 * time.Millisecond
		tn.checkpointEvery = 20 * time.Millisecond
		tn.autoResume = []time.Duration{25 * time.Millisecond, 25 * time.Millisecond}
		tn.maxProviderRetries = 2
	}
	h.reboot()

	id1 := h.submit("rel", "Long.Outage.One", "")
	id2 := h.submit("rel", "Long.Outage.Two", "")

	// Wait until automatic retries are exhausted and both jobs park waiting for manual Resume.
	h.waitQueue(id1, 15*time.Second, "manual resume after retry cap", func(it *LiveQueueItem) bool {
		return it != nil && it.State == "paused" && strings.Contains(strings.ToLower(it.Status), "press resume")
	})
	h.waitQueue(id2, 5*time.Second, "second job parked too", func(it *LiveQueueItem) bool {
		return it != nil && it.State == "paused" && strings.Contains(strings.ToLower(it.Status), "press resume")
	})

	connsAfterCap := srv.Stats().TotalConns
	time.Sleep(150 * time.Millisecond)
	if got := srv.Stats().TotalConns; got != connsAfterCap {
		t.Fatalf("engine kept retrying after maxProviderRetries: conns grew from %d to %d", connsAfterCap, got)
	}

	// Bring the provider back and simulate the user pressing Resume All.
	down.Store(false)
	h.svc.native.PauseAll(false)

	done1 := h.waitCompleted(id1, 20*time.Second)
	done2 := h.waitCompleted(id2, 20*time.Second)
	if done1.Failed || done2.Failed {
		t.Fatalf("jobs should succeed after resume: job1=%+v job2=%+v", done1, done2)
	}
	assertFilesIdentical(t, h.outputDir(id1), files)
	assertFilesIdentical(t, h.outputDir(id2), files)
}

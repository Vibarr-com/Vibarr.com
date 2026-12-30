package downloads

import (
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// A fresh release without PAR2 files that is missing an article on the first pass pauses briefly
// and re-checks once automatically; if the article has propagated by then, the job succeeds.
func TestNativeUsenetNoPar2RetriesOnceForPropagation(t *testing.T) {
	files := plainSet(2, 10)
	srv := nntptest.New()
	srv.AddSet("rel", files)
	var firstMissSeen atomic.Bool
	srv.Fault = func(_ string, file, part, attempt int) nntptest.Fault {
		if file == 0 && part == 5 && attempt == 1 {
			firstMissSeen.Store(true)
			return nntptest.FaultMissing
		}
		return nntptest.FaultNone
	}
	h := newProviderHarness(t, srv, 2)
	id := h.submit("rel", "Fresh.NoPar2.Release", "")
	done := h.waitCompleted(id, 20*time.Second)
	if !firstMissSeen.Load() {
		t.Fatal("test setup failed: missing article fault never triggered")
	}
	if done.Failed {
		t.Fatalf("expected no-PAR2 release to succeed after propagation retry, failed: %s", done.FailReason)
	}
	assertFilesIdentical(t, h.outputDir(id), files)
}

// If a no-PAR2 release is still missing an article after its single propagation retry, it fails
// cleanly and removes its partial files from Staging.
func TestNativeUsenetNoPar2FailsAfterPropagationRetryStillMissing(t *testing.T) {
	files := plainSet(2, 10)
	srv := nntptest.New()
	srv.AddSet("rel", files)
	var misses atomic.Int64
	srv.Fault = func(_ string, file, part, _ int) nntptest.Fault {
		if file == 0 && part == 5 {
			misses.Add(1)
			return nntptest.FaultMissing
		}
		return nntptest.FaultNone
	}
	h := newProviderHarness(t, srv, 2)
	id := h.submit("rel", "Truly.Dead.NoPar2", "")
	dir := h.outputDir(id)
	done := h.waitCompleted(id, 20*time.Second)
	if !done.Failed {
		t.Fatal("expected permanently missing no-PAR2 release to fail after retry")
	}
	if !strings.Contains(done.FailReason, "missing on your Usenet provider") {
		t.Fatalf("expected clear dead-release reason, got %q", done.FailReason)
	}
	if got := misses.Load(); got < 2 {
		t.Fatalf("expected article to be checked at least twice (initial + propagation retry), got %d", got)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected partial files removed after final failure, stat: %v", err)
	}
}

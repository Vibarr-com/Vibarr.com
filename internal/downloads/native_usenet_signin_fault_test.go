package downloads

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// A provider whose sign-in service is briefly out of order must not park the download until
// someone presses Resume: it is tried again and finishes on its own.
func TestNativeUsenetSignInServerFaultResumesOnItsOwn(t *testing.T) {
	srv := nntptest.New()
	files := plainSet(1, 20)
	srv.AddSet("rel", files)
	var faults atomic.Int64
	srv.SignInFault = func(attempt int) string {
		if attempt <= 4 {
			faults.Add(1)
			return "503 Authentication backend unavailable"
		}
		return ""
	}
	h := newProviderHarness(t, srv, 3)
	id := h.submit("rel", "Release.2024.1080p", "")
	done := h.waitCompleted(id, 30*time.Second)
	if done.Failed {
		t.Fatalf("job failed: %s", done.FailReason)
	}
	if faults.Load() == 0 {
		t.Fatal("the sign-in fault never happened")
	}
	assertFilesIdentical(t, h.outputDir(id), files)
}

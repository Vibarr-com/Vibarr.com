package downloads

import (
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// A provider that refuses connections over the account's limit with a plain "481 Authentication
// failed" must not pause a job its other connections are downloading.
func TestNativeUsenetSignInRefusalAtTheLimitDoesNotPauseTheJob(t *testing.T) {
	const segSize = 4096
	files := []nntptest.File{
		{Name: "Show.S01E01.mkv", Size: 40 * segSize, SegSize: segSize, Seed: 11, Prefix: mkvMagic},
	}
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.MaxConns = 2
	srv.LimitAfterAuth = true
	srv.LimitReply = "481 Authentication failed"
	srv.BodyDelay = 2 * time.Millisecond
	h := newNativeHarness(t, srv, 8)
	id := h.submit("rel", "Show.S01E01", "")
	done := h.waitCompleted(id, 30*time.Second)
	if done.Failed {
		t.Fatalf("job failed: %s", done.FailReason)
	}
	assertFilesIdentical(t, h.outputDir(id), files)
}

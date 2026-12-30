package downloads

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

func (h *nativeHarness) missingSegments(extID string) int {
	e := h.svc.native
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, j := range e.queue {
		if j.ExternalID == extID {
			j.mu.Lock()
			n := len(j.MissingSegments)
			j.mu.Unlock()
			return n
		}
	}
	return -1
}

// When the primary provider cannot be asked and the backup answers 430, the article is not
// recorded as missing: the job pauses as a provider outage and completes once the primary is back.
func TestNativeUsenetPrimaryOutageWithBackupMissingPauses(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fault     nntptest.Fault
		badSignIn bool
	}{
		{name: "primary at connection limit", fault: nntptest.FaultConnLimit},
		{name: "primary transfers break", fault: nntptest.FaultReset},
		{name: "primary refuses sign-in", badSignIn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := plainSet(2, 8)
			var primaryDown atomic.Bool
			primaryDown.Store(true)
			primary := nntptest.New()
			primary.AddSet("rel", files)
			if tc.badSignIn {
				primary.User, primary.Pass = "user", "changed"
			}
			primary.Fault = func(string, int, int, int) nntptest.Fault {
				if primaryDown.Load() && !tc.badSignIn {
					return tc.fault
				}
				return nntptest.FaultNone
			}
			backup := nntptest.New()
			backup.User, backup.Pass = "user", "pass"
			backup.AddSet("rel", files)
			backup.Fault = func(_ string, _, part, _ int) nntptest.Fault {
				if part%4 == 0 {
					return nntptest.FaultMissing
				}
				return nntptest.FaultNone
			}
			backupAddr, err := backup.Start("127.0.0.1:0", nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(backup.Close)

			h := newNativeHarness(t, primary, 2)
			h.tune = func(tn *nativeTuning) {
				fastRetries(tn)
				tn.autoResume = []time.Duration{30 * time.Millisecond}
				tn.maxProviderRetries = 2
				tn.recentDelivery = 200 * time.Millisecond
			}
			h.reboot()
			if _, err := h.svc.AddClient(context.Background(), AddClientInput{
				Name: "Backup", Kind: ClientKindVibarrUsenet,
				BaseURL: fmt.Sprintf("nntp://%s?conns=2", backupAddr), Username: "user", Secret: "pass",
			}); err != nil {
				t.Fatal(err)
			}

			id := h.submit("rel", "Primary.Down.Backup.Missing", "")
			// The primary stays down through every automatic retry until the job waits for Resume.
			h.waitQueue(id, 30*time.Second, "pause waiting for Resume", func(it *LiveQueueItem) bool {
				return it == nil || it.State == "paused" && strings.Contains(strings.ToLower(it.Status), "press resume")
			})
			if c := h.completed(id); c != nil {
				t.Fatalf("job finished during a provider outage: %+v", c)
			}
			if n := h.missingSegments(id); n != 0 {
				t.Fatalf("%d articles recorded as missing while the primary provider was down", n)
			}

			if tc.badSignIn {
				return
			}
			primaryDown.Store(false)
			h.svc.native.PauseAll(false)
			done := h.waitCompleted(id, 30*time.Second)
			if done.Failed {
				t.Fatalf("job failed after the primary came back: %s", done.FailReason)
			}
			assertFilesIdentical(t, h.outputDir(id), files)
		})
	}
}

package downloads

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// The main provider works but lacks one article, and the backup cannot be asked for it. Only that
// job waits for the backup, and once its automatic retries are used up the article counts as missing.
func TestNativeUsenetBackupOutageDoesNotHoldTheQueue(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fault  nntptest.Fault
		closed bool
		par2   bool
	}{
		{name: "backup at connection limit", fault: nntptest.FaultConnLimit},
		{name: "backup transfers break", fault: nntptest.FaultReset},
		{name: "backup unreachable", closed: true},
		{name: "repair files cover the gap", closed: true, par2: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gap := plainSet(1, 8)
			if tc.par2 {
				gap = append(gap, nntptest.File{Name: "data.vol000+20.par2", Size: 20 * 4096, SegSize: 4096, Seed: 99})
			}
			whole := plainSet(2, 4)
			main := nntptest.New()
			main.AddSet("gap", gap)
			main.AddSet("whole", whole)
			main.Fault = func(set string, file, part, _ int) nntptest.Fault {
				if set == "gap" && file == 0 && part == 3 {
					return nntptest.FaultMissing
				}
				return nntptest.FaultNone
			}
			backup := nntptest.New()
			backup.User, backup.Pass = "user", "pass"
			backup.AddSet("gap", gap)
			backup.Fault = func(string, int, int, int) nntptest.Fault { return tc.fault }
			backupAddr, err := backup.Start("127.0.0.1:0", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.closed {
				backup.Close()
			} else {
				t.Cleanup(backup.Close)
			}

			h := newNativeHarness(t, main, 2)
			h.tune = func(tn *nativeTuning) {
				fastRetries(tn)
				tn.autoResume = []time.Duration{400 * time.Millisecond}
				tn.maxProviderRetries = 3
			}
			h.reboot()
			if _, err := h.svc.AddClient(context.Background(), AddClientInput{
				Name: "Backup", Kind: ClientKindVibarrUsenet,
				BaseURL: fmt.Sprintf("nntp://%s?conns=2", backupAddr), Username: "user", Secret: "pass",
			}); err != nil {
				t.Fatal(err)
			}

			waiting := h.submit("gap", "Gap.On.Main", "")
			next := h.submit("whole", "Whole.On.Main", "")
			if done := h.waitCompleted(next, 20*time.Second); done.Failed {
				t.Fatalf("the next job failed: %s", done.FailReason)
			}
			if n := h.missingSegments(waiting); n != 0 {
				t.Fatalf("missing articles while the backup still has retries left: got %d, want 0 with the job queued", n)
			}
			done := h.waitCompleted(waiting, 20*time.Second)
			if stopped := strings.Contains(done.FailReason, "stopped early"); stopped == tc.par2 {
				t.Fatalf("stopped early = %v, want %v (%q)", stopped, !tc.par2, done.FailReason)
			}
		})
	}
}

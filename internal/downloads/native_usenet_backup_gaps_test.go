package downloads

import (
	"context"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// The main provider lacks several articles spread over a release and the backup stays away. The
// automatic retries are waited out once for the job, not again for every gap.
func TestNativeUsenetBackupOutageWaitsOnceForAllGaps(t *testing.T) {
	files := append(plainSet(1, 60), nntptest.File{Name: "data.vol000+20.par2", Size: 20 * 4096, SegSize: 4096, Seed: 99})
	main := nntptest.New()
	main.AddSet("gaps", files)
	main.Fault = func(_ string, file, part, _ int) nntptest.Fault {
		if file == 0 && part%8 == 3 {
			return nntptest.FaultMissing
		}
		return nntptest.FaultNone
	}
	backup := nntptest.New()
	backupAddr, err := backup.Start("127.0.0.1:0", nil)
	if err != nil {
		t.Fatal(err)
	}
	backup.Close()

	h := newNativeHarness(t, main, 2)
	h.tune = func(tn *nativeTuning) {
		fastRetries(tn)
		tn.autoResume = []time.Duration{time.Second}
		tn.maxProviderRetries = 3
	}
	h.reboot()
	if _, err := h.svc.AddClient(context.Background(), AddClientInput{
		Name: "Backup", Kind: ClientKindVibarrUsenet,
		BaseURL: "nntp://" + backupAddr + "?conns=2", Username: "user", Secret: "pass",
	}); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	h.waitCompleted(h.submit("gaps", "Gaps.On.Main", ""), 30*time.Second)
	// Three waits of one second; waiting again for later gaps takes at least twelve.
	if took := time.Since(start); took > 9*time.Second {
		t.Fatalf("finished after %s: the retries were waited out more than once", took)
	}
}

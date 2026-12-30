package downloads

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// By the time a dead release is listed as failed, its partial files are already gone.
func TestNativeUsenetDeadReleaseFolderIsGoneWhenTheFailureIsListed(t *testing.T) {
	files := plainSet(10, 50)
	files = append(files, nntptest.File{Name: "data.vol000+02.par2", Size: 2 * 4096, SegSize: 4096, Seed: 99})
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.Fault = func(_ string, file, _, _ int) nntptest.Fault {
		if file < 10 {
			return nntptest.FaultMissing
		}
		return nntptest.FaultNone
	}
	h := newProviderHarness(t, srv, 4)
	for round := 0; round < 15; round++ {
		id := h.submit("rel", fmt.Sprintf("Taken.Down.%d", round), "")
		deadline := time.Now().Add(20 * time.Second)
		for h.completed(id) == nil {
			if time.Now().After(deadline) {
				t.Fatalf("round %d: job never failed", round)
			}
			runtime.Gosched()
		}
		entries, err := os.ReadDir(h.staging)
		if err != nil {
			t.Fatalf("round %d: read staging: %v", round, err)
		}
		var names []string
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			names = append(names, e.Name())
		}
		if len(names) != 0 {
			t.Fatalf("round %d: the failure is listed while job folder(s) are still in staging: %v", round, names)
		}
	}
}

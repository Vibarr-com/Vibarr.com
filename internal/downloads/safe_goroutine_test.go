package downloads

import (
	"strings"
	"sync"
	"testing"
)

func TestRunSafeIsolatesWorkerPanicWithoutCrashing(t *testing.T) {
	var wg sync.WaitGroup
	errs := make([]error, 2)

	wg.Add(2)
	go func() {
		defer wg.Done()
		errs[0] = runSafe("poll_queue", "BrokenClient", func() {
			panic("unexpected nil payload")
		})
	}()
	go func() {
		defer wg.Done()
		errs[1] = runSafe("poll_queue", "HealthyClient", func() {})
	}()
	wg.Wait()

	if errs[0] == nil || !strings.Contains(errs[0].Error(), "internal error") {
		t.Fatalf("expected recovered error for panicking worker, got %v", errs[0])
	}
	if errs[1] != nil {
		t.Fatalf("healthy sibling worker should succeed, got %v", errs[1])
	}
}

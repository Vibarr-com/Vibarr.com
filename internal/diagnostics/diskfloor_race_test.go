package diagnostics

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestProbeFreeSpaceConcurrentCallersShareResult(t *testing.T) {
	origFn := freeSpaceFn
	origTimeout := volumeProbeTimeout
	t.Cleanup(func() {
		freeSpaceFn = origFn
		volumeProbeTimeout = origTimeout
	})

	var calls atomic.Int32
	freeSpaceFn = func(string) (float64, error) {
		calls.Add(1)
		time.Sleep(40 * time.Millisecond)
		return 123.5, nil
	}
	volumeProbeTimeout = 2 * time.Second

	path := t.TempDir()
	const callers = 6
	var wg sync.WaitGroup
	errs := make([]error, callers)
	vals := make([]float64, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			vals[idx], errs[idx] = probeFreeSpace(path, true, "missing")
		}(i)
	}
	wg.Wait()

	for i := 0; i < callers; i++ {
		if errs[i] != nil {
			t.Fatalf("caller %d got unexpected error: %v", i, errs[i])
		}
		if vals[i] != 123.5 {
			t.Fatalf("caller %d got %.1f, want 123.5", i, vals[i])
		}
	}
	if n := calls.Load(); n > 2 {
		t.Fatalf("expected concurrent probes to coalesce, got %d underlying calls", n)
	}
}

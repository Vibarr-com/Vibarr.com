package diagnostics

import (
	"context"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/unpack"
)

var (
	unpackCheckMu    sync.Mutex
	unpackCheckAt    time.Time
	unpackCheckCache CheckResult
)

// checkUnpackEngines reports what can unpack and repair downloads on this machine. Unpacking
// and repair are built in, so the row is informational; looking for the optional fallback tools
// starts each one once, which is why the result is kept for a few minutes.
func checkUnpackEngines(ctx context.Context) CheckResult {
	unpackCheckMu.Lock()
	defer unpackCheckMu.Unlock()
	if !unpackCheckAt.IsZero() && time.Since(unpackCheckAt) < 5*time.Minute {
		return unpackCheckCache
	}
	unpackCheckCache = CheckResult{
		Name:   "Download Unpack & Repair",
		Status: "ok",
		Detail: unpack.DetectEngines(ctx).Summary(),
	}
	unpackCheckAt = time.Now()
	return unpackCheckCache
}

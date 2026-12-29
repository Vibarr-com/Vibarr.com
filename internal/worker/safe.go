package worker

import (
	"log/slog"
	"runtime/debug"
	"sync/atomic"
)

// panicsRecovered counts panics caught in background lanes (exposed for tests/diagnostics).
var panicsRecovered atomic.Int64

// safely runs fn and converts a panic into a logged error so one bad record or a buggy
// integration can never take the whole daemon down. Each lane keeps ticking afterwards.
func safely(lane string, fn func()) {
	defer func() {
		if rec := recover(); rec != nil {
			panicsRecovered.Add(1)
			slog.Error("background task panic recovered", "lane", lane, "panic", rec, "stack", string(debug.Stack()))
		}
	}()
	fn()
}

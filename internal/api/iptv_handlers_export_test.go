package api

import "time"

// SetIPTVStreamRecheckForTest shortens how often running Live TV streams re-check access.
func SetIPTVStreamRecheckForTest(d time.Duration) (restore func()) {
	prev := iptvStreamRecheck.Swap(int64(d))
	return func() { iptvStreamRecheck.Store(prev) }
}

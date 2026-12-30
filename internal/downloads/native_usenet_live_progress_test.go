package downloads

import (
	"testing"
)

func TestNativeLiveQueueCapsProgressBelowHundredUntilAllSegmentsSettled(t *testing.T) {
	eng := newNativeUsenetEngine(nil)
	eng.mu.Lock()
	eng.queue = []*nativeUsenetJob{
		{
			ClientID:      1,
			ClientName:    "Built-In",
			ExternalID:    "vibarr_nzb_testpct",
			Title:         "Example.Movie.2024.1080p",
			State:         nativeStateDownloading,
			TotalBytes:    10_000_000,
			SettledBytes:  9_999_000, // 99.99% would round to 100.0% without clamping
			TotalSegments: 100,
			DoneSegCount:  99,
		},
	}
	eng.mu.Unlock()

	items := eng.PollQueue(1)
	if len(items) != 1 {
		t.Fatalf("expected 1 live item, got %d", len(items))
	}
	if items[0].ProgressPct >= 100.0 {
		t.Fatalf("progress_pct = %.1f while 1 segment is still pending; must stay < 100.0", items[0].ProgressPct)
	}
	if items[0].ProgressPct != 99.9 {
		t.Fatalf("progress_pct = %.1f, want 99.9", items[0].ProgressPct)
	}
}

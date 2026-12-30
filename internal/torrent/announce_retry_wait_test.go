package torrent

import (
	"testing"
	"time"
)

func TestAnnounceRetryWaitGrowsToHalfAnHour(t *testing.T) {
	for failures, want := range map[int]time.Duration{
		1: 15 * time.Second, 2: 30 * time.Second, 3: time.Minute, 7: 16 * time.Minute, 8: 30 * time.Minute, 5000: 30 * time.Minute,
	} {
		if got := announceRetryWait(failures); got != want {
			t.Errorf("after %d failures: %v, want %v", failures, got, want)
		}
	}
}

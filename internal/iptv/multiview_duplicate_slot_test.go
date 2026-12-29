package iptv

import (
	"context"
	"testing"
)

// Two streams of one viewer on the same channel must never fold into a single counted screen
// while both keep running.
func TestMultiviewAdmitNeverLeavesAnUncountedStream(t *testing.T) {
	ctx := context.Background()
	slots := NewViewerSlots()
	const max = 3

	first, _, ok := slots.ClaimChannel(ctx, "user:7", "ch:1", max)
	if !ok {
		t.Fatal("first stream refused")
	}
	if _, err := slots.AdmitMultiviewGroup("user:7", 7, false, []int64{1}, max); err != nil {
		t.Fatalf("first grid: %v", err)
	}
	second, _, ok := slots.ClaimChannel(ctx, "user:7", "ch:1", max)
	if !ok {
		t.Fatal("second stream refused")
	}
	if got := slots.InUse(); got != 2 {
		t.Fatalf("screens in use before the second grid: got %d, want 2", got)
	}
	if _, err := slots.AdmitMultiviewGroup("user:7", 7, false, []int64{1}, max); err != nil {
		t.Fatalf("second grid: %v", err)
	}

	running := 0
	for _, c := range []context.Context{first, second} {
		if c.Err() == nil {
			running++
		}
	}
	if got := slots.InUse(); running != got {
		t.Fatalf("%d streams still running but only %d screens counted", running, got)
	}
}

package jobs

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestJobTimestampsFixedWidthLexicographicOrder(t *testing.T) {
	t1 := time.Date(2026, 12, 12, 11, 14, 3, 100_000_000, time.UTC)
	t2 := time.Date(2026, 12, 12, 11, 14, 3, 101_000_000, time.UTC)
	s1 := t1.Format(jobTimeFormat)
	s2 := t2.Format(jobTimeFormat)
	if len(s1) != len(s2) || !(s1 < s2) {
		t.Fatalf("expected fixed-width ordered timestamps: %q < %q", s1, s2)
	}

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	q := NewQueue(dbm)
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		if _, err := q.Enqueue(ctx, "system.sweep", nil, 1, ""); err != nil {
			t.Fatalf("Enqueue %d: %v", i, err)
		}
		j, err := q.ClaimNext(ctx, 30)
		if err != nil || j == nil {
			t.Fatalf("ClaimNext %d failed: j=%v err=%v", i, j, err)
		}
		if err := q.Complete(ctx, j.ID); err != nil {
			t.Fatalf("Complete %d: %v", i, err)
		}
	}
}

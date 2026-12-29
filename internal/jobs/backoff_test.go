package jobs

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestFailWithLeaseAppliesExponentialBackoff(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	ctx := context.Background()
	q := NewQueue(dbm)

	j, err := q.Enqueue(ctx, "test.backoff", nil, 1, "idem-backoff")
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := q.ClaimNext(ctx, 60)
	if err != nil || claimed == nil || claimed.ID != j.ID {
		t.Fatalf("ClaimNext = %+v err=%v", claimed, err)
	}

	before := time.Now().UTC()
	if err := q.FailWithLease(ctx, claimed.ID, claimed.LeaseToken, "transient error"); err != nil {
		t.Fatalf("FailWithLease: %v", err)
	}

	// Immediate ClaimNext must NOT claim the backed-off job right away.
	if again, err := q.ClaimNext(ctx, 60); err != nil || again != nil {
		t.Fatalf("expected nil claim during backoff window, got %+v err=%v", again, err)
	}

	var state, runAfterStr string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT state, run_after FROM jobs WHERE id = ?", j.ID).Scan(&state, &runAfterStr); err != nil {
		t.Fatal(err)
	}
	if state != "queued" {
		t.Fatalf("state = %q, want queued", state)
	}
	ra, err := time.Parse(jobTimeFormat, runAfterStr)
	if err != nil {
		t.Fatalf("parse run_after %q: %v", runAfterStr, err)
	}
	if delta := ra.Sub(before); delta < 10*time.Second || delta > 30*time.Second {
		t.Fatalf("attempt 1 backoff = %v, want ~15s", delta)
	}
}

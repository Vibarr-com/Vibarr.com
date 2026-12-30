package jobs

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestJobLeaseFencingPreventsStaleWorkerOverwrite(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	q := NewQueue(dbm)

	// 1. Cancelling a running job must block stale Complete / Fail / Heartbeat from overwriting 'cancelled'.
	j1, err := q.Enqueue(ctx, "hunt.sweep", nil, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	claimed1, err := q.ClaimNext(ctx, 60)
	if err != nil || claimed1 == nil || claimed1.LeaseToken == "" {
		t.Fatalf("ClaimNext #1 = %+v %v, want non-empty LeaseToken", claimed1, err)
	}
	if err := q.Cancel(ctx, j1.ID); err != nil {
		t.Fatal(err)
	}
	if err := q.CompleteWithLease(ctx, j1.ID, claimed1.LeaseToken); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("CompleteWithLease on cancelled job = %v, want ErrLeaseLost", err)
	}
	if err := q.Complete(ctx, j1.ID); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("Complete on cancelled job = %v, want ErrLeaseLost", err)
	}
	if err := q.FailWithLease(ctx, j1.ID, claimed1.LeaseToken, "late err"); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("FailWithLease on cancelled job = %v, want ErrLeaseLost", err)
	}
	if err := q.HeartbeatWithLease(ctx, j1.ID, claimed1.LeaseToken, 60); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("HeartbeatWithLease on cancelled job = %v, want ErrLeaseLost", err)
	}
	var state string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT state FROM jobs WHERE id = ?", j1.ID).Scan(&state); err != nil || state != "cancelled" {
		t.Fatalf("job1 state = %q (%v), want cancelled", state, err)
	}

	// 2. When a lease expires and a second worker reclaims the job, worker 1's old token must fail with ErrLeaseLost
	// while worker 2's fresh token succeeds.
	j2, err := q.Enqueue(ctx, "hunt.sweep", nil, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	w1, err := q.ClaimNext(ctx, 60)
	if err != nil || w1 == nil {
		t.Fatalf("ClaimNext worker1: %+v %v", w1, err)
	}
	expired := time.Now().UTC().Add(-time.Minute).Format(jobTimeFormat)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE jobs SET lease_until = ? WHERE id = ?", expired, j2.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := q.ReclaimExpiredLeases(ctx); err != nil || n != 1 {
		t.Fatalf("ReclaimExpiredLeases = %d %v, want 1", n, err)
	}
	w2, err := q.ClaimNext(ctx, 60)
	if err != nil || w2 == nil || w2.LeaseToken == "" || w2.LeaseToken == w1.LeaseToken {
		t.Fatalf("ClaimNext worker2 = %+v %v, want distinct LeaseToken", w2, err)
	}
	if err := q.CompleteWithLease(ctx, j2.ID, w1.LeaseToken); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale worker1 CompleteWithLease = %v, want ErrLeaseLost", err)
	}
	if err := q.CompleteWithLease(ctx, j2.ID, w2.LeaseToken); err != nil {
		t.Fatalf("current worker2 CompleteWithLease = %v, want nil", err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "SELECT state FROM jobs WHERE id = ?", j2.ID).Scan(&state); err != nil || state != "completed" {
		t.Fatalf("job2 state = %q (%v), want completed", state, err)
	}
}

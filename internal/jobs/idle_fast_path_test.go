package jobs

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestIdleZeroWriteFastPathAndLeaseReclaim(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	q := NewQueue(dbm)
	ctx := context.Background()

	// Empty queue fast-paths return nil / 0 cleanly.
	if j, err := q.ClaimNextKinds(ctx, 60, "", "channel.%", "media.transcode"); err != nil || j != nil {
		t.Fatalf("expected (nil, nil) on empty queue, got (%+v, %v)", j, err)
	}
	if n, err := q.ReclaimExpiredLeases(ctx); err != nil || n != 0 {
		t.Fatalf("expected (0, nil) with no expired leases, got (%d, %v)", n, err)
	}

	// Enqueue, claim, expire lease in DB, then verify ReclaimExpiredLeases reclaims it and ClaimNext claims it again.
	enq, err := q.Enqueue(ctx, "system.sweep", nil, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := q.ClaimNext(ctx, 60)
	if err != nil || claimed == nil || claimed.ID != enq.ID {
		t.Fatalf("expected to claim job %d, got %+v err=%v", enq.ID, claimed, err)
	}
	expired := time.Now().UTC().Add(-time.Minute).Format(jobTimeFormat)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE jobs SET lease_until = ? WHERE id = ?", expired, enq.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	n, err := q.ReclaimExpiredLeases(ctx)
	if err != nil || n != 1 {
		t.Fatalf("expected 1 expired lease reclaimed, got %d err=%v", n, err)
	}
	reclaimedJob, err := q.ClaimNext(ctx, 60)
	if err != nil || reclaimedJob == nil || reclaimedJob.ID != enq.ID || reclaimedJob.Attempts != 2 {
		t.Fatalf("expected reclaimed job with attempts=2, got %+v err=%v", reclaimedJob, err)
	}
}

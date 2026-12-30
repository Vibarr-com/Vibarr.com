package jobs

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestFailStaleBootJobSparesLiveLeases(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	state := func(id int64) string {
		t.Helper()
		var st string
		if err := dbm.Main.QueryRow("SELECT state FROM jobs WHERE id = ?", id).Scan(&st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	earlier := NewQueue(dbm)
	interrupted, err := earlier.Enqueue(ctx, "media.transcode", nil, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if c, err := earlier.ClaimNext(ctx, 900); err != nil || c == nil || c.ID != interrupted.ID {
		t.Fatalf("claim by the earlier run: %+v %v", c, err)
	}
	waiting, err := earlier.Enqueue(ctx, "media.transcode", nil, 0, "")
	if err != nil {
		t.Fatal(err)
	}

	current := NewQueue(dbm)
	if err := current.FailStaleBootJob(ctx, interrupted.ID, "interrupted by restart"); err != nil {
		t.Fatalf("job left running by an earlier run: %v", err)
	}
	if st := state(interrupted.ID); st != "failed" {
		t.Fatalf("interrupted job state = %q, want failed", st)
	}

	live, err := current.ClaimNext(ctx, 900)
	if err != nil || live == nil || live.ID != waiting.ID {
		t.Fatalf("claim by this run: %+v %v", live, err)
	}
	if err := current.FailStaleBootJob(ctx, live.ID, "interrupted by restart"); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("job held by a live worker of this run: err = %v, want ErrLeaseLost", err)
	}
	if st := state(live.ID); st != "running" {
		t.Fatalf("live job state = %q, want running", st)
	}
	if err := current.CompleteWithLease(ctx, live.ID, live.LeaseToken); err != nil {
		t.Fatalf("the live worker lost its job: %v", err)
	}
	if err := current.FailStaleBootJob(ctx, live.ID, "late"); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("finished job: err = %v, want ErrLeaseLost", err)
	}
}

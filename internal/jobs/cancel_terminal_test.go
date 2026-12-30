package jobs

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCancelDoesNotOverwriteTerminalJobs(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	q := NewQueue(dbm)
	jDone, err := q.Enqueue(ctx, "test.done", nil, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	claimedDone, err := q.ClaimNext(ctx, 60)
	if err != nil || claimedDone == nil || claimedDone.ID != jDone.ID {
		t.Fatalf("claim done job: %v %+v", err, claimedDone)
	}
	if err := q.CompleteWithLease(ctx, claimedDone.ID, claimedDone.LeaseToken); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if err := q.Cancel(ctx, jDone.ID); err != nil {
		t.Fatalf("cancel completed: %v", err)
	}

	jFail, err := q.Enqueue(ctx, "test.fail", nil, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	claimedFail, err := q.ClaimNext(ctx, 60)
	if err != nil || claimedFail == nil || claimedFail.ID != jFail.ID {
		t.Fatalf("claim fail job: %v %+v", err, claimedFail)
	}
	if err := q.FailTerminalWithLease(ctx, claimedFail.ID, claimedFail.LeaseToken, "boom"); err != nil {
		t.Fatalf("fail terminal: %v", err)
	}
	if err := q.Cancel(ctx, jFail.ID); err != nil {
		t.Fatalf("cancel failed: %v", err)
	}

	list, err := q.List(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	states := map[int64]string{}
	for _, j := range list {
		states[j.ID] = j.State
	}
	if states[jDone.ID] != "completed" {
		t.Fatalf("completed job state overwritten by Cancel: got %q", states[jDone.ID])
	}
	if states[jFail.ID] != "failed" {
		t.Fatalf("failed job state overwritten by Cancel: got %q", states[jFail.ID])
	}
}

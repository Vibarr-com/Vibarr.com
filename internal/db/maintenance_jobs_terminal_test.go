package db_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/jobs"
)

// Jobs finished through the queue API end in 'completed', 'failed' or 'cancelled'. Maintenance must prune
// every terminal state once it is older than the retention window, or the jobs table grows forever.
func TestMaintainPrunesJobsInEveryTerminalStateTheQueueWrites(t *testing.T) {
	dir := t.TempDir()
	m, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ctx := context.Background()
	q := jobs.NewQueue(m)

	mk := func(kind string) int64 {
		t.Helper()
		j, err := q.Enqueue(ctx, kind, nil, 0, "")
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		return j.ID
	}
	completedID, cancelledID, failedID, queuedID, runningID := mk("a"), mk("b"), mk("c"), mk("d"), mk("e")
	if err := q.Complete(ctx, completedID); err != nil {
		t.Fatal(err)
	}
	if err := q.Cancel(ctx, cancelledID); err != nil {
		t.Fatal(err)
	}
	if err := q.FailTerminal(ctx, failedID, "boom"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.ClaimNextKinds(ctx, 3600, "e"); err != nil {
		t.Fatal(err)
	}
	stateOf := func(id int64) string {
		var s string
		if err := m.Main.QueryRowContext(ctx, "SELECT state FROM jobs WHERE id = ?", id).Scan(&s); err != nil {
			if err == sql.ErrNoRows {
				return "<deleted>"
			}
			t.Fatal(err)
		}
		return s
	}
	for id, want := range map[int64]string{completedID: "completed", cancelledID: "cancelled", failedID: "failed", queuedID: "queued", runningID: "running"} {
		if got := stateOf(id); got != want {
			t.Fatalf("job %d state = %q, want %q (queue API changed its terminal states?)", id, got, want)
		}
	}

	// Inside the 14-day retention window nothing may be pruned.
	if rep := m.Maintain(ctx, time.Now().Add(13*24*time.Hour)); rep.OldJobsPruned != 0 {
		t.Fatalf("pruned %d jobs younger than the retention window", rep.OldJobsPruned)
	}
	// Past the window: all three terminal states go, queued and running stay.
	rep := m.Maintain(ctx, time.Now().Add(15*24*time.Hour))
	if rep.OldJobsPruned != 3 {
		t.Errorf("OldJobsPruned = %d, want 3 (completed + cancelled + failed)", rep.OldJobsPruned)
	}
	for _, id := range []int64{completedID, cancelledID, failedID} {
		if got := stateOf(id); got != "<deleted>" {
			t.Errorf("terminal job %d (%s) survived maintenance past retention", id, got)
		}
	}
	for _, id := range []int64{queuedID, runningID} {
		if got := stateOf(id); got == "<deleted>" {
			t.Errorf("active job %d was pruned", id)
		}
	}
}

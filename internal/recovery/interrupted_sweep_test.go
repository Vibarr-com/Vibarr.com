package recovery

import (
	"context"
	"testing"
	"time"
)

func TestSweepInterruptedDuringASearchLeavesTheFailureForTheNextSweep(t *testing.T) {
	e := newRecoveryEnv(t)
	e.enableAuto(t)
	id := e.fail("Dune.2021.2160p.REMUX-FAILED", time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.hunt.duringFind = cancel
	if rep := e.svc.Sweep(ctx); len(rep.Attempts) != 0 {
		t.Fatalf("an interrupted search is not an attempt, got %+v", rep.Attempts)
	}
	var rows int
	if err := e.dbm.Main.QueryRow("SELECT COUNT(*) FROM download_recovery_attempts WHERE download_id = ?", id).Scan(&rows); err != nil {
		t.Fatalf("count attempts: %v", err)
	}
	if rows != 0 {
		t.Fatalf("an interrupted search must not be recorded, got %d rows", rows)
	}

	e.hunt.duringFind = nil
	rep := e.svc.Sweep(context.Background())
	if len(rep.Attempts) != 1 || rep.Attempts[0].DownloadID != id || rep.Attempts[0].Outcome != OutcomeGrabbed {
		t.Fatalf("the next sweep must search the same download again, got %+v", rep.Attempts)
	}
}

func TestSweepDeadlineDuringALaterSearchLeavesThatFailureForTheNextSweep(t *testing.T) {
	e := newRecoveryEnv(t)
	e.enableAuto(t)
	e.hunt.candidates = nil
	first := e.fail("Dune.2021.2160p.REMUX-FAILED", 2*time.Hour)
	e.fail("Dune.2021.1080p.BluRay-FAILED", time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.hunt.duringFind = func() {
		if e.hunt.searches == 2 {
			cancel()
		}
	}
	rep := e.svc.Sweep(deadlineCtx{ctx})
	if e.hunt.searches != 2 {
		t.Fatalf("expected two searches, got %d", e.hunt.searches)
	}
	if len(rep.Attempts) != 1 || rep.Attempts[0].DownloadID != first {
		t.Fatalf("only the finished search is an attempt, got %+v", rep.Attempts)
	}
}

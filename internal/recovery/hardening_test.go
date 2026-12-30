package recovery

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/hunt"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestRecoveryBlocksWhenEpisodeGrabbedOrSeasonPackActive(t *testing.T) {
	e := newRecoveryEnv(t)
	ctx := context.Background()
	sr, err := tv.NewService(e.dbm).AddSeries(ctx, tv.AddSeriesInput{
		Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 5,
	})
	if err != nil || len(sr.Episodes) < 5 {
		t.Fatalf("AddSeries: %v", err)
	}
	ep5 := sr.Episodes[4]
	ts := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	var failedID int64
	if err := e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			"INSERT INTO downloads (title_id, episode_id, release_title, protocol, state, created_at, updated_at) VALUES (?, ?, 'Severance.S01E05-BAD', 'usenet', 'failed', ?, ?) RETURNING id",
			sr.ID, ep5.ID, ts, ts).Scan(&failedID)
	}); err != nil {
		t.Fatal(err)
	}

	// Case 1: Episode 5 is already marked 'grabbed' (e.g. covered by a running season pack).
	_ = e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE episodes SET status = 'grabbed' WHERE id = ?", ep5.ID)
		return err
	})
	if _, err := e.svc.SearchAgain(ctx, failedID); !errors.Is(err, ErrTargetSatisfied) {
		t.Fatalf("grabbed episode must block recovery, got %v", err)
	}

	// Case 2: Episode status is 'missing', but a title-level season pack download is active.
	_ = e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE episodes SET status = 'missing' WHERE id = ?", ep5.ID); err != nil {
			return err
		}
		_, err := tx.Exec(
			"INSERT INTO downloads (title_id, slot_id, episode_id, release_title, protocol, state, created_at, updated_at) VALUES (?, 0, 0, 'Severance.S01.1080p-PACK', 'usenet', 'downloading', ?, ?)",
			sr.ID, ts, ts)
		return err
	})
	if _, err := e.svc.SearchAgain(ctx, failedID); !errors.Is(err, ErrTargetSatisfied) {
		t.Fatalf("active title-level season pack must block episode recovery, got %v", err)
	}
}

// deadlineCtx reports an expired deadline once its parent is canceled.
type deadlineCtx struct{ context.Context }

func (c deadlineCtx) Err() error {
	if c.Context.Err() != nil {
		return context.DeadlineExceeded
	}
	return nil
}

func TestRecoveryRecordsAttemptThatUsedTheWholeSweepAndPreservesAutoOrigin(t *testing.T) {
	e := newRecoveryEnv(t)
	e.enableAuto(t)
	ctx := context.Background()
	failed := e.fail("Dune.2021.1080p.FAILED", time.Hour)

	// Force error with multi-byte UTF-8 > 300 chars and let the sweep deadline pass mid-search.
	cancelCtx, cancel := context.WithCancel(ctx)
	e.hunt.grabErr["Dune.2021.1080p.WEB-DL-FIRST"] = errors.New(strings.Repeat("日本語エラー", 80))
	e.hunt.grabErr["Dune.2021.1080p.WEB-DL-SECOND"] = errors.New(strings.Repeat("日本語エラー", 80))
	e.hunt.duringFind = func() {
		cancel()
	}

	rep := e.svc.Sweep(deadlineCtx{cancelCtx})
	if len(rep.Attempts) != 1 {
		t.Fatalf("expected 1 sweep attempt, got %+v", rep.Attempts)
	}

	var origin, detail string
	if err := e.dbm.Main.QueryRow(
		"SELECT origin, detail FROM download_recovery_attempts WHERE download_id = ?", failed,
	).Scan(&origin, &detail); err != nil {
		t.Fatalf("attempt must be persisted even after the sweep deadline: %v", err)
	}
	if origin != OriginAutomatic {
		t.Fatalf("expected automatic origin, got %q", origin)
	}
	if !utf8.ValidString(detail) {
		t.Fatalf("truncated detail is invalid UTF-8: %q", detail)
	}

	// Follow up with a manual SearchAgain: automatic origin must be preserved so daily auto cap is not reset.
	e.hunt.duringFind = nil
	e.hunt.grabErr = map[string]error{}
	if _, err := e.svc.SearchAgain(ctx, failed); err != nil {
		t.Fatalf("manual SearchAgain: %v", err)
	}
	if err := e.dbm.Main.QueryRow(
		"SELECT origin FROM download_recovery_attempts WHERE download_id = ?", failed,
	).Scan(&origin); err != nil {
		t.Fatal(err)
	}
	if origin != OriginAutomatic {
		t.Fatalf("manual retry must preserve automatic origin for cap accounting, got %q", origin)
	}
}

func TestRecoverySerializesConcurrentCallsPerTarget(t *testing.T) {
	e := newRecoveryEnv(t)
	ctx := context.Background()
	failed := e.fail("Dune.2021.2160p.REMUX-GONE", time.Hour)

	e.hunt.candidates = []hunt.Candidate{
		{ID: "a", ReleaseTitle: "Dune.2021.1080p.WEB-DL-FIRST", Accepted: true},
		{ID: "b", ReleaseTitle: "Dune.2021.1080p.WEB-DL-SECOND", Accepted: true},
	}
	e.hunt.duringFind = func() {
		time.Sleep(40 * time.Millisecond)
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	atts := make([]Attempt, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			atts[idx], errs[idx] = e.svc.SearchAgain(ctx, failed)
		}(i)
	}
	wg.Wait()

	grabbed := 0
	satisfied := 0
	for i := 0; i < 2; i++ {
		if errs[i] == nil && atts[i].Outcome == OutcomeGrabbed {
			grabbed++
		} else if errors.Is(errs[i], ErrTargetSatisfied) {
			satisfied++
		} else {
			t.Fatalf("call %d unexpected result: att=%+v err=%v", i, atts[i], errs[i])
		}
	}
	if grabbed != 1 || satisfied != 1 {
		t.Fatalf("expected exactly 1 grab and 1 ErrTargetSatisfied, got grabbed=%d satisfied=%d", grabbed, satisfied)
	}
}

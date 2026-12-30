package indexers

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAbandonedSearchesDoNotQueueUpBehindAnIndexer(t *testing.T) {
	svc := &Service{nextAllowed: map[int64]time.Time{}, minPace: 50 * time.Millisecond}

	if err := svc.waitIndexerPace(context.Background(), 7); err != nil {
		t.Fatalf("first call: %v", err)
	}
	for i := 0; i < 100; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
		_ = svc.waitIndexerPace(ctx, 7)
		cancel()
	}
	gone, cancelGone := context.WithCancel(context.Background())
	cancelGone()
	for i := 0; i < 100; i++ {
		_ = svc.waitIndexerPace(gone, 7)
	}

	svc.paceMu.Lock()
	ahead := time.Until(svc.nextAllowed[7])
	svc.paceMu.Unlock()
	if ahead > 4*svc.minPace {
		t.Fatalf("searches that gave up still hold the indexer for %v", ahead)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	if err := svc.waitIndexerPace(ctx, 7); err != nil {
		t.Fatalf("a new search must still get its turn: %v", err)
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("new search waited %v behind searches that gave up", d)
	}
}

func TestSearchThatCannotGetATurnInTimeFailsAtOnceAsBusy(t *testing.T) {
	svc := &Service{nextAllowed: map[int64]time.Time{}, minPace: 50 * time.Millisecond}
	svc.nextAllowed[7] = time.Now().Add(10 * time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := svc.waitIndexerPace(ctx, 7)
	if !errors.Is(err, errIndexerBusy) {
		t.Fatalf("expected the busy error, got %v", err)
	}
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("a hopeless wait must fail at once, took %v", d)
	}
	svc.paceMu.Lock()
	ahead := time.Until(svc.nextAllowed[7])
	svc.paceMu.Unlock()
	if ahead > 10*time.Second {
		t.Fatalf("a refused search must not take a turn, queue is %v ahead", ahead)
	}
}

func TestSearchCancelledWhileWaitingHandsItsTurnBack(t *testing.T) {
	svc := &Service{nextAllowed: map[int64]time.Time{}, minPace: 300 * time.Millisecond}

	if err := svc.waitIndexerPace(context.Background(), 7); err != nil {
		t.Fatalf("first call: %v", err)
	}
	svc.paceMu.Lock()
	before := svc.nextAllowed[7]
	svc.paceMu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- svc.waitIndexerPace(ctx, 7) }()

	queued := false
	for i := 0; i < 200 && !queued; i++ {
		svc.paceMu.Lock()
		queued = svc.nextAllowed[7].After(before)
		svc.paceMu.Unlock()
		if !queued {
			time.Sleep(time.Millisecond)
		}
	}
	if !queued {
		t.Fatalf("the waiting search never took a turn")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected the cancel error, got %v", err)
	}

	svc.paceMu.Lock()
	after := svc.nextAllowed[7]
	svc.paceMu.Unlock()
	if !after.Equal(before) {
		t.Fatalf("a search cancelled while waiting kept its turn: queue moved by %v", after.Sub(before))
	}
}

package events

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestPublishDeliversMonotonicIDsUnderConcurrency(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	bus := NewBus(dbm)
	ch, unsub := bus.Subscribe()
	defer unsub()

	const (
		workers = 16
		perWork = 8
		total   = workers * perWork
	)

	var recvErr error
	var gotCount int
	recvDone := make(chan struct{})
	go func() {
		defer close(recvDone)
		var lastID int64
		for ev := range ch {
			gotCount++
			if ev.ID <= lastID && recvErr == nil {
				recvErr = fmt.Errorf("out-of-order event delivery: got ID %d after %d", ev.ID, lastID)
			}
			lastID = ev.ID
			if gotCount >= total {
				return
			}
		}
	}()

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < perWork; i++ {
				if _, err := bus.Publish(context.Background(), "test.concurrent", map[string]any{"w": worker, "i": i}, "job", "1"); err != nil {
					t.Errorf("Publish: %v", err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	<-recvDone

	if recvErr != nil {
		t.Fatal(recvErr)
	}
	if gotCount != total {
		t.Fatalf("received %d events, want %d", gotCount, total)
	}
}

func TestPublishSerializesInsertAndFanoutOrder(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	bus := NewBus(dbm)
	ch, unsub := bus.Subscribe()
	defer unsub()

	enteredFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	bus.beforeFanout = func(id int64) {
		if id == 1 {
			close(enteredFirst)
			<-releaseFirst
		}
	}

	firstDone := make(chan error, 1)
	go func() {
		_, err := bus.Publish(context.Background(), "test.first", nil, "job", "1")
		firstDone <- err
	}()
	<-enteredFirst

	secondDone := make(chan error, 1)
	go func() {
		_, err := bus.Publish(context.Background(), "test.second", nil, "job", "2")
		secondDone <- err
	}()

	close(releaseFirst)
	if err := <-firstDone; err != nil {
		t.Fatalf("first Publish: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("second Publish: %v", err)
	}

	ev1 := <-ch
	ev2 := <-ch
	if ev1.ID != 1 || ev2.ID != 2 {
		t.Fatalf("expected events in order [1, 2], got [%d, %d]", ev1.ID, ev2.ID)
	}
}

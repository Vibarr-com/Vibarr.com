package events

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestEphemeralBurstDoesNotStarvePersistedEvents(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	bus := NewBus(dbm)
	ch, cancel := bus.Subscribe()
	defer cancel()

	// Flood ephemeral progress ticks without draining.
	for i := 0; i < 300; i++ {
		bus.PublishEphemeral("transcode.progress", map[string]any{"pct": i}, "transcode", "1")
	}

	// A real persisted event published afterwards MUST still fit in the buffer and be received.
	published, err := bus.Publish(context.Background(), "download.imported", map[string]any{"id": 99}, "download", "99")
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}

	found := false
	for len(ch) > 0 {
		ev, ok := <-ch
		if !ok {
			t.Fatal("channel closed unexpectedly during ephemeral burst")
		}
		if ev.ID == published.ID && ev.Type == "download.imported" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("persisted event %d was dropped because ephemeral ticks filled the buffer", published.ID)
	}
}

func TestSlowSubscriberClosesOnPersistedOverflowForResync(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	bus := NewBus(dbm)
	ch, cancel := bus.Subscribe()

	// Publish more persisted events than the subscriber buffer can hold without reading.
	for i := 0; i < 140; i++ {
		if _, err := bus.Publish(context.Background(), "movie.added", map[string]any{"n": i}, "movie", "1"); err != nil {
			t.Fatalf("Publish %d: %v", i, err)
		}
	}

	// Drain until the channel closes (signaling SSE to reconnect with Last-Event-ID).
	closed := false
	for i := 0; i < 200; i++ {
		select {
		case _, ok := <-ch:
			if !ok {
				closed = true
			}
		default:
			i = 200
		}
		if closed {
			break
		}
	}
	if !closed {
		t.Fatal("expected lagging subscriber channel to close on persisted event overflow so SSE reconnects via Last-Event-ID")
	}
	if got := bus.SubscriberCount(); got != 0 {
		t.Fatalf("SubscriberCount after overflow close = %d, want 0", got)
	}
	// Calling cancel after overflow close must be safe and idempotent.
	cancel()
	cancel()
}

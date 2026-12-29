package activity

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
)

func TestHasMoreDetectsExportTruncation(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	bus := events.NewBus(dbm)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if _, err := bus.Publish(ctx, "test.event", map[string]any{"n": i}, "job", "1"); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}

	svc := NewService(dbm)
	more, err := svc.HasMore(ctx, Query{}, 3)
	if err != nil {
		t.Fatalf("HasMore(3): %v", err)
	}
	if !more {
		t.Fatalf("expected HasMore(3) = true for 5 events")
	}
	more, err = svc.HasMore(ctx, Query{}, 5)
	if err != nil {
		t.Fatalf("HasMore(5): %v", err)
	}
	if more {
		t.Fatalf("expected HasMore(5) = false for 5 events")
	}
}

package events_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
)

func countEvents(t *testing.T, dbm *db.Manager, eventType string) int {
	t.Helper()
	var n int
	if err := dbm.Activity.QueryRow("SELECT COUNT(*) FROM events WHERE type = ?", eventType).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRepeatedProviderPauseKeepsOneRowPerDownload(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	bus := events.NewBus(dbm)
	ctx := context.Background()
	pause := func(id, reason string) {
		t.Helper()
		if _, err := bus.Publish(ctx, "download.provider_paused", map[string]any{"external_id": id, "reason": reason}, "download", id); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 50; i++ {
		pause("a", "provider down")
		pause("b", "provider down")
	}
	if n := countEvents(t, dbm, "download.provider_paused"); n != 2 {
		t.Fatalf("stored %d pause events for 2 downloads, want 2", n)
	}

	pause("a", "login refused")
	if n := countEvents(t, dbm, "download.provider_paused"); n != 3 {
		t.Fatalf("a new reason must be kept as its own event: %d", n)
	}

	if _, err := bus.Publish(ctx, "download.grabbed", map[string]any{"external_id": "a"}, "download", "a"); err != nil {
		t.Fatal(err)
	}
	pause("a", "login refused")
	if n := countEvents(t, dbm, "download.provider_paused"); n != 4 {
		t.Fatalf("a pause after other activity must be kept: %d", n)
	}

	for i := 0; i < 3; i++ {
		if _, err := bus.Publish(ctx, "download.failed", map[string]any{"external_id": "c"}, "download", "c"); err != nil {
			t.Fatal(err)
		}
	}
	if n := countEvents(t, dbm, "download.failed"); n != 3 {
		t.Fatalf("other event types must never be collapsed: %d", n)
	}
}

package events

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestListLatestReturnsNewestEvents(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	bus := NewBus(dbm)
	ctx := context.Background()
	var ids []int64
	for i := 0; i < 20; i++ {
		ev, err := bus.Publish(ctx, "test.event", map[string]any{"n": i}, "test", "1")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, ev.ID)
	}

	got, err := bus.ListLatest(ctx, 5)
	if err != nil {
		t.Fatalf("ListLatest: %v", err)
	}
	if len(got) != 5 {
		t.Fatalf("len(ListLatest) = %d, want 5", len(got))
	}
	want := ids[15:]
	for i := range want {
		if got[i].ID != want[i] {
			t.Fatalf("got[%d].ID = %d, want %d (oldest-to-newest of latest 5)", i, got[i].ID, want[i])
		}
	}
}

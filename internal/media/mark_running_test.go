package media

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestMarkRunningRejectsCancelledRow(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	store := NewTranscodeStore(dbm)
	ctx := context.Background()
	tj, err := store.Create(ctx, "Movies/CancelRace.mkv", "1080p-h264-compat", "software", StoredOptions{}, true, 1024, 1)
	if err != nil {
		t.Fatal(err)
	}

	changed, err := store.MarkCancelled(ctx, tj.ID)
	if err != nil || !changed {
		t.Fatalf("MarkCancelled: changed=%v err=%v", changed, err)
	}

	err = store.MarkRunning(ctx, tj.ID, "libx264", "Movies/CancelRace.mp4")
	if !errors.Is(err, ErrNotQueued) {
		t.Fatalf("expected ErrNotQueued, got %v", err)
	}

	row, err := store.Load(ctx, tj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != "cancelled" {
		t.Fatalf("expected state='cancelled' to stay intact, got %q", row.State)
	}

	// MarkCompleted and MarkOriginalKept must also refuse to overwrite a cancelled row.
	if err := store.MarkCompleted(ctx, tj.ID, "Movies/CancelRace.mp4", "libx264", 512); err != nil {
		t.Fatalf("MarkCompleted returned unexpected error: %v", err)
	}
	row, err = store.Load(ctx, tj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != "cancelled" {
		t.Fatalf("MarkCompleted overwrote cancelled row with %q", row.State)
	}

	if err := store.MarkOriginalKept(ctx, tj.ID, "not smaller"); err != nil {
		t.Fatalf("MarkOriginalKept returned unexpected error: %v", err)
	}
	row, err = store.Load(ctx, tj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != "cancelled" {
		t.Fatalf("MarkOriginalKept overwrote cancelled row with %q", row.State)
	}
}

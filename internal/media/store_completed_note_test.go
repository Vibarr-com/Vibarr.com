package media

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCompletedJobDoesNotKeepTheNoteFromAnEarlierDeferral(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	store := NewTranscodeStore(dbm)
	ctx := context.Background()
	tj, err := store.Create(ctx, "Movies/Movie.mkv", "1080p-h264-compat", "software", StoredOptions{}, true, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkRunning(ctx, tj.ID, "libx264", "Movies/Movie.mp4"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkQueued(ctx, tj.ID, "stopped because Vibarr was shutting down"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkRunning(ctx, tj.ID, "libx264", "Movies/Movie.mp4"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkCompleted(ctx, tj.ID, "Movies/Movie.mp4", "libx264", 5); err != nil {
		t.Fatal(err)
	}
	row, err := store.Load(ctx, tj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != "completed" || row.Error != "" {
		t.Fatalf("a finished job still shows state=%q error=%q", row.State, row.Error)
	}
}

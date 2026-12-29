package library

import (
	"context"
	"testing"
	"time"
)

// Counting every file of a large library must not queue behind a running write, nor keep
// writes waiting while it counts.
func TestFolderCountsDoNotUseTheWriteConnection(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	main, err := f.svc.MainRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := f.title("movie", "A")
	f.slot(m, "HD", "Movies/A/a.mkv", nil)

	busy, err := f.dbm.Main.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()

	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	counts, err := f.svc.titleAndFileCounts(qctx, main.ID)
	if err != nil {
		t.Fatalf("counts while a write was running: %v", err)
	}
	if c := counts[main.ID]; c[0] != 1 || c[1] != 1 {
		t.Fatalf("main folder counts = %v, want 1 title and 1 file", c)
	}
}

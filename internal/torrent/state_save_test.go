package torrent

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

type warnCounter struct{ n atomic.Int64 }

func (w *warnCounter) Enabled(context.Context, slog.Level) bool { return true }
func (w *warnCounter) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
		w.n.Add(1)
	}
	return nil
}
func (w *warnCounter) WithAttrs([]slog.Attr) slog.Handler { return w }
func (w *warnCounter) WithGroup(string) slog.Handler      { return w }

// While the resume state cannot be written (full or read-only disk) the engine must retry at
// its normal save pace, not warn on every tick, and must save once the disk works again.
func TestTorrentStateSaveFailureDoesNotWarnEveryTick(t *testing.T) {
	dir := t.TempDir()
	blocked := filepath.Join(dir, "config")
	if err := os.WriteFile(blocked, []byte("not a folder"), 0o644); err != nil {
		t.Fatal(err)
	}
	warns := &warnCounter{}
	e := New(Options{ConfigDir: blocked, Logger: slog.New(warns)})
	for i := 0; i < 20; i++ {
		e.markDirty()
		e.saveStateIfDirty(false)
	}
	if n := warns.n.Load(); n != 1 {
		t.Fatalf("expected one warning for the failed save, got %d", n)
	}
	if !e.dirty.Load() {
		t.Fatal("a failed save must stay pending")
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	e.saveStateIfDirty(true)
	if _, err := os.Stat(filepath.Join(blocked, stateFileName)); err != nil {
		t.Fatalf("the state was not saved once the folder became writable: %v", err)
	}
}

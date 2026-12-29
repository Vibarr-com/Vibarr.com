package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

func TestLeftoverImportTempFilesAreSwept(t *testing.T) {
	dir := t.TempDir()
	day := 48 * time.Hour
	show := filepath.Join(dir, "TV", "Show", "Season 01")
	if err := os.MkdirAll(show, 0o755); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(show, "Show - S01E01.mkv.vibarr.import.tmp")
	fresh := filepath.Join(show, "Show - S01E02.mkv.vibarr.import.tmp")
	writing := filepath.Join(show, "Show - S01E03.mkv.vibarr.import.tmp")
	user := filepath.Join(show, "Show - S01E04.mkv.vibarr.import.notes.tmp")
	writeAged(t, orphan, "partial copy", day)
	writeAged(t, fresh, "copy in progress elsewhere", time.Minute)
	writeAged(t, writing, "copy in progress here", day)
	writeAged(t, user, "user file", day)
	activeImportTemps.Store(writing, struct{}{})
	t.Cleanup(func() { activeImportTemps.Delete(writing) })

	RemoveUpgradeLeftovers(dir, time.Now().Add(-24*time.Hour))

	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("a day-old import temp file should be removed: %v", err)
	}
	for _, keep := range []string{fresh, writing, user} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("%s must stay: %v", filepath.Base(keep), err)
		}
	}
}

func TestPanicInBackgroundSweepIsContained(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbm.Close() })
	imp := New(dbm, downloads.NewService(dbm), nil, Config{
		StagingDir: func(context.Context) string { panic("staging lookup failed") },
		MediaDir:   func(context.Context) string { return dir },
	}, Options{})

	if got := imp.SweepAsync(context.Background()); got != "started" {
		t.Fatalf("first sweep: %s", got)
	}
	drained := make(chan struct{})
	go func() {
		imp.DrainAsync()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(5 * time.Second):
		t.Fatal("the background sweep did not finish after its panic")
	}
	imp.ResumeAsync()
	if imp.sweeping.Load() {
		t.Fatal("a sweep that panicked must not stay marked as running")
	}
	if got := imp.SweepAsync(context.Background()); got != "started" {
		t.Fatalf("a later sweep should start, got %s", got)
	}
	imp.DrainAsync()
}

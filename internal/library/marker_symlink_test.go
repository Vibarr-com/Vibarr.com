package library

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestWriteRootMarkerSafeRefusesSymlinkAndPreservesTarget(t *testing.T) {
	dir := t.TempDir()
	rootDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(dir, "important.db")
	orig := []byte("ORIGINAL_DB_BYTES")
	if err := os.WriteFile(victim, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(rootDir, rootMarkerFilename)
	if err := os.Symlink(victim, markerPath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if err := writeRootMarkerSafe(rootDir, "rt_test123"); err == nil {
		t.Fatal("expected writeRootMarkerSafe to refuse symlinked marker")
	}
	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(orig) {
		t.Fatalf("symlink target was modified: got %q, want %q", string(got), string(orig))
	}

	// Dangling symlink must also be refused so it cannot create an arbitrary target file.
	_ = os.Remove(markerPath)
	dangling := filepath.Join(dir, "created_outside.txt")
	if err := os.Symlink(dangling, markerPath); err != nil {
		t.Fatal(err)
	}
	if err := writeRootMarkerSafe(rootDir, "rt_test123"); err == nil {
		t.Fatal("expected writeRootMarkerSafe to refuse dangling symlink")
	}
	if _, err := os.Stat(dangling); !os.IsNotExist(err) {
		t.Fatalf("dangling symlink target was created: %v", err)
	}
}

func TestAddRootRejectsConcurrentNestedOverlap(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	mainDir := filepath.Join(dir, "main")
	parentDir := filepath.Join(dir, "pool")
	childDir := filepath.Join(parentDir, "nested")
	for _, p := range []string{mainDir, parentDir, childDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	svc := New(dbm, Options{
		MainPath: func(context.Context) string { return mainDir },
	})
	if err := svc.EnsureSeeded(ctx); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	paths := []string{parentDir, childDir}
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = svc.AddRoot(ctx, AddInput{Path: paths[idx], Label: "R", MediaKind: KindAny})
		}(i)
	}
	wg.Wait()

	succeeded := 0
	for _, e := range errs {
		if e == nil {
			succeeded++
		}
	}
	if succeeded != 1 {
		t.Fatalf("expected exactly 1 concurrent nested AddRoot to succeed, got %d (errs=%v)", succeeded, errs)
	}
}

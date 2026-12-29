package downloads

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

// The replacement-search callback is kept in a package-level table, so a closed Service must
// take itself out or it stays reachable, with everything the callback holds, for the life of the process.
func TestClosingTheServiceDropsItsSwappedTargetsCallback(t *testing.T) {
	swappedHooksMu.RLock()
	before := len(swappedHooks)
	swappedHooksMu.RUnlock()

	for i := 0; i < 10; i++ {
		dir := t.TempDir()
		dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "logs.db"))
		if err != nil {
			t.Fatal(err)
		}
		svc := NewService(dbm)
		svc.SetOnSwappedTargets(func(context.Context, []SwappedTarget) {})
		svc.Close()
		_ = dbm.Close()
		if svc.HasOnSwappedTargets() {
			t.Fatal("a closed Service still has its callback registered")
		}
	}

	swappedHooksMu.RLock()
	after := len(swappedHooks)
	swappedHooksMu.RUnlock()
	if after != before {
		t.Fatalf("callback table grew from %d to %d entries after every Service was closed", before, after)
	}
}

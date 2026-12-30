package downloads

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCycle149WorkspacePolicyAndQueueOwnershipFailClosedOnDBErrors(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewService(dbm)
	// Enable Queue Guard failed-import cleanup so it runs loadQueueOwnership.
	if _, err := svc.SaveSwaparrConfig(context.Background(), SwaparrConfig{
		Enabled:             true,
		DryRun:              false,
		MaxStrikes:          1,
		MaxDownloadMin:      10,
		RemoveFromClient:    true,
		RemoveFailedImports: true,
	}); err != nil {
		t.Fatal(err)
	}

	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()

	// 1. Workspace protocol guard must fail closed on DB read error.
	if err := svc.savedWorkspaceDenies(cancelCtx, "torrent"); err == nil {
		t.Fatalf("expected savedWorkspaceDenies to fail closed on cancelled context")
	}

	// 2. loadQueueOwnership must return an error on DB read failure.
	if _, err := svc.loadQueueOwnership(cancelCtx); err == nil {
		t.Fatalf("expected loadQueueOwnership to fail closed on cancelled context")
	}

	// 3. Queue Guard EvaluateStalled and EvaluateFailedImports must both fail closed (0 actions).
	rep := svc.EvaluateStalled(cancelCtx, []LiveQueueItem{{
		ClientID: 1, Kind: ClientKindVibarrTorrent, ExternalID: "abc", Title: "Some.Torrent", Stalled: true,
	}}, nil)
	if rep.Checked != 0 || rep.Swapped != 0 || len(rep.Errors) == 0 {
		t.Fatalf("expected EvaluateStalled to fail closed on DB error, got %+v", rep)
	}

	cleanedFail, _ := svc.EvaluateFailedImports(cancelCtx, []CompletedDownload{{ClientID: 1, ExternalID: "abc", Failed: true}})
	if cleanedFail != 0 {
		t.Fatalf("expected EvaluateFailedImports to fail closed with 0 actions, got cleaned=%d", cleanedFail)
	}
}

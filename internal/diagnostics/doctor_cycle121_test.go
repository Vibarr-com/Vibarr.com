package diagnostics_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
)

func TestCycle121DoctorIncludesDBSizeFragmentationAndSynchronizedCheckpoint(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	rep := diagnostics.RunDoctorWithPaths(context.Background(), dbm, dir, "", "", 5.0)
	seenFrag := false
	seenMainSize := false
	for _, c := range rep.Checks {
		if c.Name == "SQLite Storage & Fragmentation" && c.Status == "ok" {
			seenFrag = true
			if !strings.Contains(c.Detail, "Total SQLite footprint") {
				t.Fatalf("unexpected fragmentation detail: %q", c.Detail)
			}
		}
		if c.Name == "SQLite Main DB Integrity" && strings.Contains(c.Detail, "DB ") {
			seenMainSize = true
		}
	}
	if !seenFrag {
		t.Fatalf("expected SQLite Storage & Fragmentation check in doctor report: %+v", rep.Checks)
	}
	if !seenMainSize {
		t.Fatalf("expected DB size in SQLite Main DB Integrity detail: %+v", rep.Checks)
	}

	res := diagnostics.CheckpointWAL(context.Background(), dbm)
	if res["ok"] != true {
		t.Fatalf("CheckpointWAL returned not ok: %+v", res)
	}
	mainDet, ok := res["main"].(*db.WALCheckpointDetail)
	if !ok || mainDet == nil || !mainDet.MemoryShrunk || mainDet.Error != "" {
		t.Fatalf("unexpected main checkpoint detail: %#v", res["main"])
	}
}

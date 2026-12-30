package downloads

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestNativeUsenetRestoreRejectsNewerCheckpointsWithoutDeletingThem(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	staging := filepath.Join(dir, "staging")
	sdir := filepath.Join(staging, nativeStateDirName)
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		t.Fatal(err)
	}
	nzb := []byte(`<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file poster="p" date="1" subject="test.mkv (1/1)"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="10" number="1">seg1@example.invalid</segment></segments></file></nzb>`)
	old := time.Now().Add(-48 * time.Hour)
	writeJob := func(id string, version int) {
		t.Helper()
		raw, _ := json.Marshal(persistedNativeJob{Version: version, ExternalID: id, ClientName: "Built-In", Title: id, Paused: true})
		for name, body := range map[string][]byte{id + ".json": raw, id + ".nzb": nzb} {
			p := filepath.Join(sdir, name)
			if err := os.WriteFile(p, body, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatal(err)
			}
		}
		folder := filepath.Join(staging, id)
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, nativeJobMarkerName), []byte(id), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "part.mkv.part"), []byte("partial data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(folder, old, old); err != nil {
			t.Fatal(err)
		}
	}
	const current, future = "vibarr_nzb_current", "vibarr_nzb_future"
	writeJob(current, nativeJobStateVersion)
	writeJob(future, nativeJobStateVersion+1)

	svc := NewService(dbm)
	defer svc.Close()
	svc.SetNativeStagingDir(staging)
	svc.native.SetTuningForTest(func(tn *nativeTuning) { tn.orphanAfter = 0 })
	svc.RestoreNativeQueue(context.Background())

	svc.native.mu.Lock()
	queued := map[string]bool{}
	for _, j := range svc.native.queue {
		queued[j.ExternalID] = true
	}
	svc.native.mu.Unlock()
	if !queued[current] {
		t.Fatalf("a current checkpoint was not restored: %v", queued)
	}
	if queued[future] {
		t.Fatal("a checkpoint from a newer version was loaded instead of rejected")
	}
	for _, p := range []string{
		filepath.Join(sdir, future+".json"),
		filepath.Join(sdir, future+".nzb"),
		filepath.Join(staging, future, "part.mkv.part"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("rejected job lost %s: %v", p, err)
		}
	}

	svc.native.sweep(context.Background())
	if _, err := os.Stat(filepath.Join(staging, future, "part.mkv.part")); err != nil {
		t.Fatalf("a later sweep removed the newer job's data: %v", err)
	}
}

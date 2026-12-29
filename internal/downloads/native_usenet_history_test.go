package downloads

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNativeHistoryTrimKeepsJobsStillWaitingForImport(t *testing.T) {
	dir := t.TempDir()
	dbm := openRoutingDB(t, dir)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := dbm.Main.Exec(
		"INSERT INTO download_clients (id, name, kind, base_url, username, secret, category, enabled, created_at, updated_at) "+
			"VALUES (7, 'Built-In', 'vibarr_usenet', '', '', '', 'vibarr', 1, ?, ?)", now, now); err != nil {
		t.Fatal(err)
	}
	waiting := fmt.Sprintf("vibarr_nzb_%012x", 0)
	if _, err := dbm.Main.Exec(
		"INSERT INTO downloads (release_title, protocol, state, client_id, external_id, created_at, updated_at) "+
			"VALUES ('Example.Release.1080p', 'usenet', 'completed', 7, ?, ?, ?)", waiting, now, now); err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(dir, "staging")
	svc := NewService(dbm)
	svc.SetNativeStagingDir(staging)
	defer svc.Close()
	for i := 0; i < maxNativeCompletedKeep+5; i++ {
		finishTestJob(svc.native, fmt.Sprintf("vibarr_nzb_%012x", i), filepath.Join(staging, "out"), false, "")
	}
	if _, err := os.Stat(filepath.Join(staging, nativeStateDirName, waiting+nativeOutcomeSuffix)); err != nil {
		t.Fatalf("the outcome of a job still waiting for import was dropped: %v", err)
	}
	if _, err := os.Stat(filepath.Join(staging, nativeStateDirName, fmt.Sprintf("vibarr_nzb_%012x", 1)+nativeOutcomeSuffix)); !os.IsNotExist(err) {
		t.Fatal("old outcomes nothing waits for should still be dropped")
	}
	found := false
	for _, c := range svc.native.PollCompleted(7) {
		if c.ExternalID == waiting {
			found = true
		}
	}
	if !found {
		t.Fatal("a job still waiting for import must stay in the completed list")
	}

	second := NewService(dbm)
	second.SetNativeStagingDir(staging)
	defer second.Close()
	found = false
	for _, c := range second.native.PollCompleted(7) {
		if c.ExternalID == waiting {
			found = true
		}
	}
	if !found {
		t.Fatal("a job still waiting for import must survive a restart beyond the history cap")
	}
}

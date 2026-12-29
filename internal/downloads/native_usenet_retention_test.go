package downloads

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func writeTestOutcome(t *testing.T, staging, extID string, failed bool, finishedAt time.Time) string {
	t.Helper()
	stateDir := filepath.Join(staging, nativeStateDirName)
	outDir := filepath.Join(staging, "job-"+extID)
	for _, d := range []string{stateDir, outDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outDir, "payload.part01.rar"), make([]byte, 128), 0o644); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"client_id":7,"kind":"vibarr_usenet","external_id":%q,"name":"Example","output_path":%q,"failed":%t,"finished_at":%d}`,
		extID, outDir, failed, finishedAt.UnixNano())
	if err := os.WriteFile(filepath.Join(stateDir, extID+nativeOutcomeSuffix), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return outDir
}

func TestOldFailedBuiltInJobsAreRemovedFromStaging(t *testing.T) {
	staging := t.TempDir()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	oldFailed := writeTestOutcome(t, staging, "vibarr_nzb_oldfailed001", true, now.Add(-25*time.Hour))
	newFailed := writeTestOutcome(t, staging, "vibarr_nzb_newfailed001", true, now.Add(-2*time.Hour))
	oldDone := writeTestOutcome(t, staging, "vibarr_nzb_olddone00001", false, now.Add(-72*time.Hour))

	svc := NewService(nil)
	svc.SetNativeStagingDir(staging)
	defer svc.Close()

	if n := svc.PruneFailedNativeJobs(context.Background(), now, 24*time.Hour); n != 1 {
		t.Fatalf("pruned %d jobs, want 1", n)
	}
	if _, err := os.Stat(oldFailed); !os.IsNotExist(err) {
		t.Fatal("a failed job older than the retention must be removed with its files")
	}
	for _, keep := range []string{newFailed, oldDone} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("%s must be kept: %v", filepath.Base(keep), err)
		}
	}
	left := map[string]bool{}
	for _, c := range svc.native.PollCompleted(7) {
		left[c.ExternalID] = true
	}
	if left["vibarr_nzb_oldfailed001"] || !left["vibarr_nzb_newfailed001"] || !left["vibarr_nzb_olddone00001"] {
		t.Fatalf("unexpected history after pruning: %v", left)
	}
}

func TestImportedJobIsKeptWhileAnotherDownloadStillNeedsIt(t *testing.T) {
	dir := t.TempDir()
	staging := filepath.Join(dir, "staging")
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	svc := NewService(dbm)
	defer svc.Close()
	svc.SetNativeStagingDir(staging)
	client, err := svc.AddClient(ctx, AddClientInput{Name: "Built-In", Kind: ClientKindVibarrUsenet, BaseURL: "nntps://news.example.invalid:563", Username: "u", Secret: "p"})
	if err != nil {
		t.Fatal(err)
	}
	const extID = "vibarr_nzb_sharedjob001"
	outDir := writeTestOutcome(t, staging, extID, false, time.Now())
	var ids []int64
	for _, rel := range []string{"Show.S01E01.1080p", "Show.S01E02.1080p"} {
		item, cerr := svc.CreateDownload(ctx, rel, "usenet")
		if cerr != nil {
			t.Fatal(cerr)
		}
		ids = append(ids, item.ID)
	}
	setState := func(id int64, state string) {
		t.Helper()
		if werr := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			_, e := tx.ExecContext(ctx, "UPDATE downloads SET client_id = ?, external_id = ?, state = ? WHERE id = ?", client.ID, extID, state, id)
			return e
		}); werr != nil {
			t.Fatal(werr)
		}
	}
	setState(ids[0], "imported")
	setState(ids[1], "grabbed")
	job := CompletedDownload{ClientID: client.ID, Kind: ClientKindVibarrUsenet, ExternalID: extID, OutputPath: outDir}

	if svc.DiscardImportedJob(ctx, job) {
		t.Fatal("job discarded while another download still waits to be imported from it")
	}
	if _, err := os.Stat(outDir); err != nil {
		t.Fatalf("job folder removed too early: %v", err)
	}
	setState(ids[1], "imported")
	if !svc.DiscardImportedJob(ctx, job) {
		t.Fatal("job should be discarded once every download using it is imported")
	}
	if _, err := os.Stat(outDir); !os.IsNotExist(err) {
		t.Fatal("job folder should be gone after the last import")
	}
}

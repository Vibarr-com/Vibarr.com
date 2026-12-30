package downloads

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCompletedBuiltInJobsNothingWaitsForLeaveStagingAfterAWeek(t *testing.T) {
	dir := t.TempDir()
	staging := filepath.Join(dir, "staging")
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	ts := now.Format(time.RFC3339Nano)
	for extID, state := range map[string]string{
		"vibarr_nzb_oldfailedrow1": "failed",
		"vibarr_nzb_oldpending001": "completed",
		"vibarr_nzb_newimported01": "imported",
	} {
		if _, err := dbm.Main.Exec("INSERT INTO downloads (release_title, external_id, state, created_at, updated_at) VALUES ('Example', ?, ?, ?, ?)", extID, state, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	gone := writeTestOutcome(t, staging, "vibarr_nzb_oldfailedrow1", false, now.Add(-8*24*time.Hour))
	orphan := writeTestOutcome(t, staging, "vibarr_nzb_oldnorow0001", false, now.Add(-8*24*time.Hour))
	pending := writeTestOutcome(t, staging, "vibarr_nzb_oldpending001", false, now.Add(-8*24*time.Hour))
	recent := writeTestOutcome(t, staging, "vibarr_nzb_newimported01", false, now.Add(-2*24*time.Hour))

	svc := NewService(dbm)
	svc.SetNativeStagingDir(staging)
	defer svc.Close()

	if n := svc.PruneFailedNativeJobs(context.Background(), now, 24*time.Hour); n != 2 {
		t.Fatalf("pruned %d jobs, want 2", n)
	}
	for _, p := range []string{gone, orphan} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s must be removed from staging", filepath.Base(p))
		}
	}
	for _, p := range []string{pending, recent} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s must be kept: %v", filepath.Base(p), err)
		}
	}
}

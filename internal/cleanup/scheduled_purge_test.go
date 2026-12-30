package cleanup_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/library"
)

func TestScheduledRunPurgesExpiredFilesOfRemovedTitlesWithoutAnyLiveRule(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	created := now.AddDate(0, 0, -3).Format("2006-01-02T15:04:05Z")
	tid, _ := seedMovieSlot(t, dbm, mediaDir, "Sintel", "Movies/Sintel (2010)/Sintel (2010).mkv", "1080p", "1080p-direct", 45745, false, created)
	seedMovieSlot(t, dbm, mediaDir, "Other", "Movies/Other (2010)/Other (2010).mkv", "1080p", "1080p-direct", 1, false, created)
	if _, err := svc.TrashTitleFiles(ctx, tid, "movie"); err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec("DELETE FROM titles WHERE id = ?", tid); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(mediaDir, library.TrashDirName)

	if _, err := svc.RunScheduled(ctx, cleanup.SchedPayload{DryRun: true}); err != nil {
		t.Fatalf("RunScheduled: %v", err)
	}
	if entries, _ := os.ReadDir(bin); len(entries) != 1 {
		t.Fatalf("the file was purged before its restore window ended")
	}

	svc.SetClock(func() time.Time { return now.AddDate(0, 0, cleanup.DefaultTrashRetentionDays+1) })
	if _, err := svc.RunScheduled(ctx, cleanup.SchedPayload{DryRun: true}); err != nil {
		t.Fatalf("RunScheduled: %v", err)
	}
	if entries, _ := os.ReadDir(bin); len(entries) != 0 {
		t.Fatalf("the removed title's file is still in the recycle bin after its restore window")
	}
	if got := activeTrashRows(t, dbm); got != 0 {
		t.Fatalf("%d recycle bin entries still open", got)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, "Movies/Other (2010)/Other (2010).mkv")); err != nil {
		t.Fatalf("another title's file was touched: %v", err)
	}
}

func TestScheduledRunKeepsRulePrunedFilesWhileNoRuleIsLive(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	held := filepath.Join(mediaDir, library.TrashDirName, "held.mkv")
	writeFileAt(t, held)
	insertExpiredTrashRow(t, dbm, library.TrashDirName+"/held.mkv", now)

	if _, err := svc.RunScheduled(ctx, cleanup.SchedPayload{DryRun: true}); err != nil {
		t.Fatalf("RunScheduled: %v", err)
	}
	if _, err := os.Stat(held); err != nil {
		t.Fatalf("a rule-pruned file was purged while no rule is live: %v", err)
	}
}

func TestScheduledRunStillPurgesAndRunsOtherRulesWhenOneRuleFails(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	user := seedUser(t, dbm, "owner1", "owner")
	tid, _ := seedMovieSlot(t, dbm, mediaDir, "Watched", "Movies/Watched.mkv", "1080p", "1080p-direct", 1, false, old)
	seedWatch(t, dbm, user, tid, "Movies/Watched.mkv", 3600, 3600, true, old)
	held := filepath.Join(mediaDir, library.TrashDirName, "held.mkv")
	writeFileAt(t, held)
	insertExpiredTrashRow(t, dbm, library.TrashDirName+"/held.mkv", now)

	broken := liveGraceRule(t, svc, "movie")
	healthy := liveGraceRule(t, svc, "movie")
	// Refusing the first rule's run record makes that rule fail and leaves the second one alone.
	if _, err := dbm.Main.Exec(fmt.Sprintf("CREATE TRIGGER refuse_run BEFORE INSERT ON cleanup_runs WHEN NEW.rule_id = %d BEGIN SELECT RAISE(ABORT, 'run refused'); END", broken.ID)); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.RunScheduled(ctx, cleanup.SchedPayload{}); err == nil {
		t.Errorf("the scheduled run hides that a rule failed")
	}
	if _, err := os.Stat(held); !os.IsNotExist(err) {
		t.Errorf("an expired file stayed in the recycle bin because one rule failed: %v", err)
	}
	var runs int
	if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM cleanup_runs WHERE rule_id = ?", healthy.ID).Scan(&runs); err != nil || runs == 0 {
		t.Errorf("the healthy rule did not run (%d runs, %v)", runs, err)
	}
}

// A removal that stopped halfway leaves the title in the library with its file in the recycle bin.
func TestExpiredFilesOfATitleStillInTheLibraryAreNeverPurgedAutomatically(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	created := now.AddDate(0, 0, -3).Format("2006-01-02T15:04:05Z")
	tid, _ := seedMovieSlot(t, dbm, mediaDir, "Sintel", "Movies/Sintel (2010)/Sintel (2010).mkv", "1080p", "1080p-direct", 45745, false, created)
	seedMovieSlot(t, dbm, mediaDir, "Other", "Movies/Other (2010)/Other (2010).mkv", "1080p", "1080p-direct", 1, false, created)
	if _, err := svc.TrashTitleFiles(ctx, tid, "movie"); err != nil {
		t.Fatal(err)
	}
	svc.SetClock(func() time.Time { return now.AddDate(0, 0, cleanup.DefaultTrashRetentionDays+1) })
	liveGraceRule(t, svc, "movie")
	for _, dryRun := range []bool{true, false} {
		if _, err := svc.RunScheduled(ctx, cleanup.SchedPayload{DryRun: dryRun}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := svc.PurgeExpiredRemovedTitles(ctx); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(filepath.Join(mediaDir, library.TrashDirName)); len(entries) != 1 {
		t.Fatalf("the only copy of a title still in the library was erased")
	}
	if got := activeTrashRows(t, dbm); got != 1 {
		t.Fatalf("%d open recycle bin entries, want 1", got)
	}
}

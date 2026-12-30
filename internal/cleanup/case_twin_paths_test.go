package cleanup_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// caseInsensitiveDir reports whether dir treats names differing only in case as one file.
func caseInsensitiveDir(t *testing.T, dir string) bool {
	t.Helper()
	probe := filepath.Join(dir, "CaseProbe.tmp")
	if err := os.WriteFile(probe, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(probe)
	_, err := os.Stat(filepath.Join(dir, "caseprobe.tmp"))
	return err == nil
}

func TestApplyKeepsAFileAPinnedTitleRecordsUnderAnotherCase(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	if !caseInsensitiveDir(t, mediaDir) {
		t.Skip("the test folder tells names apart by case")
	}
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format("2006-01-02T15:04:05Z")
	owner := seedUser(t, dbm, "alice", "owner")

	const kept = "Movies/Twin (2024)/Twin (2024).mkv"
	lower := strings.ToLower(kept)
	seedMovieSlot(t, dbm, mediaDir, "Twin Kept", kept, "1080p Direct", "1080p-direct", 5001, true, old)
	watched, _ := seedMovieSlot(t, dbm, mediaDir, "Twin Watched", lower, "1080p Direct", "1080p-direct", 5002, false, old)
	seedWatch(t, dbm, owner, watched, lower, 3600, 3600, true, old)

	rule := liveWatchedRule(t, svc)
	prev, _, err := svc.Preview(ctx, rule.ID, "manual", owner)
	if err != nil {
		t.Fatal(err)
	}
	app, err := svc.Apply(ctx, rule.ID, prev.ID, "manual", owner)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(kept))); err != nil {
		t.Fatalf("the pinned title's file was removed through its lower-case twin: %v", err)
	}
	if app.Deleted != 0 {
		t.Fatalf("deleted %d, want 0", app.Deleted)
	}
	items, err := svc.ListRunItems(ctx, app.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range items {
		if it.RelPath == lower {
			found = true
			if it.Action != "protected" || it.Reason != "shared_file" {
				t.Fatalf("twin item = %s/%s, want protected/shared_file", it.Action, it.Reason)
			}
		}
	}
	if !found {
		t.Fatalf("the run does not report the twin item: %+v", items)
	}
}

func TestApplyStillRemovesAFileWhoseCaseTwinIsAnotherFile(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	if caseInsensitiveDir(t, mediaDir) {
		t.Skip("the test folder cannot hold two files differing only in case")
	}
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format("2006-01-02T15:04:05Z")
	owner := seedUser(t, dbm, "alice", "owner")

	const kept = "Movies/Twin (2024)/Twin (2024).mkv"
	lower := strings.ToLower(kept)
	seedMovieSlot(t, dbm, mediaDir, "Twin Kept", kept, "1080p Direct", "1080p-direct", 5001, true, old)
	watched, _ := seedMovieSlot(t, dbm, mediaDir, "Twin Watched", lower, "1080p Direct", "1080p-direct", 5002, false, old)
	seedWatch(t, dbm, owner, watched, lower, 3600, 3600, true, old)

	rule := liveWatchedRule(t, svc)
	prev, _, err := svc.Preview(ctx, rule.ID, "manual", owner)
	if err != nil {
		t.Fatal(err)
	}
	app, err := svc.Apply(ctx, rule.ID, prev.ID, "manual", owner)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if app.Deleted != 1 {
		t.Fatalf("deleted %d, want the watched file only", app.Deleted)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(kept))); err != nil {
		t.Fatalf("the pinned title's own file was touched: %v", err)
	}
}

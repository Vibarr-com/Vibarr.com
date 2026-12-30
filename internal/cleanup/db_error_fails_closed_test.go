package cleanup

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestSafetyChecksFailClosedOnDBErrors(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewService(dbm)

	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, _, err := svc.loadKidsAllowsets(cancelCtx); err == nil {
		t.Fatalf("expected loadKidsAllowsets to fail closed on cancelled context")
	}
	if _, err := svc.loadAvailablePathRefCounts(cancelCtx); err == nil {
		t.Fatalf("expected loadAvailablePathRefCounts to fail closed on cancelled context")
	}
	if _, err := svc.countActiveAdults(cancelCtx); err == nil {
		t.Fatalf("expected countActiveAdults to fail closed on cancelled context")
	}
	if _, err := svc.evaluateRule(cancelCtx, Rule{MediaScope: "both", WatchedScope: "all_adults"}); err == nil {
		t.Fatalf("expected evaluateRule to fail closed on cancelled context")
	}

	now := time.Now().UTC()
	state, _, who := svc.evaluateWatchStatus(cancelCtx, rawCandidate{kind: "slot", titleID: 1, itemID: 1}, now.AddDate(0, 0, -30), now.AddDate(0, 0, -30), "any_user", 1)
	if state != "mid_watch" || who != "watch_check_error" {
		t.Fatalf("expected evaluateWatchStatus to fail closed as mid_watch/watch_check_error, got state=%q who=%q", state, who)
	}
}

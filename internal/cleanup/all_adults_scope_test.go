package cleanup_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
)

func TestAllAdultsScopeWithNoActiveAdultKeepsFile(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	kid := seedUser(t, dbm, "kid1", "kid")
	tid, _ := seedMovieSlot(t, dbm, mediaDir, "Family Movie", "Movies/Family Movie/family.mkv", "1080p", "1080p-direct", 0, false, old)
	seedWatch(t, dbm, kid, tid, "Movies/Family Movie/family.mkv", 6000, 6000, true, old)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE users SET disabled = 1 WHERE role IN ('owner','member')")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name: "all adults", MediaScope: "movie", WatchedScope: "all_adults",
		Keep4K: boolPtr(false), KeepLastCopy: boolPtr(false), ProtectKids: boolPtr(false),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	prev, items, err := svc.Preview(ctx, rule.ID, "manual", kid)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if prev.Candidates != 0 {
		t.Fatalf("no adult has watched the movie, yet it is a candidate: %+v", items)
	}
}

package cleanup_test

import (
	"context"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
)

func TestBlankProfileFilterEntriesMatchNothing(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	u := seedUser(t, dbm, "owner1", "owner")
	tid, _ := seedMovieSlot(t, dbm, mediaDir, "Kept Movie", "Movies/Kept Movie/kept.mkv", "1080p", "1080p-direct", 0, false, old)
	seedWatch(t, dbm, u, tid, "Movies/Kept Movie/kept.mkv", 6000, 6000, true, old)

	for name, in := range map[string]cleanup.CreateRuleInput{
		"profiles":    {Name: "blank profiles", MatchProfilesCSV: " , ,"},
		"resolutions": {Name: "blank resolutions", MatchResolutionsCSV: ","},
	} {
		in.MediaScope = "movie"
		in.Keep4K = boolPtr(false)
		in.KeepLastCopy = boolPtr(false)
		rule, err := svc.CreateRule(ctx, in)
		if err != nil {
			t.Fatalf("%s: CreateRule: %v", name, err)
		}
		prev, items, err := svc.Preview(ctx, rule.ID, "manual", u)
		if err != nil {
			t.Fatalf("%s: Preview: %v", name, err)
		}
		if prev.Candidates != 0 {
			t.Fatalf("%s: a filter with only blank entries must match nothing, got %d candidates (%+v)", name, prev.Candidates, items)
		}
	}
}

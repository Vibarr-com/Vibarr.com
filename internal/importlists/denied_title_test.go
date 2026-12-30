package importlists

import (
	"context"
	"testing"
)

func TestSyncDoesNotRequestDeniedTitleAgain(t *testing.T) {
	svc, reqSvc, _ := openTestImportListsEnv(t, twoMovieResolver())
	list := newFeedList(t, svc, twoMovieFeed)

	first, err := svc.SyncList(context.Background(), list.ID)
	if err != nil || first.AddedCount != 2 {
		t.Fatalf("first sync = %+v, err=%v, want 2 added", first, err)
	}
	reqs, _ := reqSvc.List(context.Background())
	for _, r := range reqs {
		if r.TMDBID == 27205 {
			if _, err := reqSvc.Deny(context.Background(), r.ID); err != nil {
				t.Fatalf("Deny: %v", err)
			}
		}
	}

	second, err := svc.SyncList(context.Background(), list.ID)
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if second.AddedCount != 0 {
		t.Fatalf("second sync added %d, want 0", second.AddedCount)
	}
	reqs, _ = reqSvc.List(context.Background())
	if len(reqs) != 2 {
		t.Fatalf("got %d requests after resync, want 2", len(reqs))
	}
}

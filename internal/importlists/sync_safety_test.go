package importlists

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

const twoMovieFeed = `<?xml version="1.0"?>
<rss version="2.0"><channel>
<item><title>Inception (2010)</title><link>https://www.themoviedb.org/movie/27205</link></item>
<item><title>Interstellar (2014)</title><link>https://www.themoviedb.org/movie/157336</link></item>
</channel></rss>`

func twoMovieResolver() *stubTMDBResolver {
	return &stubTMDBResolver{byTMDB: map[int64]ResolvedMedia{
		27205:  {TMDBID: 27205, MediaType: "movie", Title: "Inception", Year: 2010},
		157336: {TMDBID: 157336, MediaType: "movie", Title: "Interstellar", Year: 2014},
	}}
}

func newFeedList(t *testing.T, svc *Service, body string) ImportList {
	t.Helper()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	svc.SetHTTPClientForTests(newLoopbackFeedClient(ts), true)
	list, err := svc.Create(context.Background(), CreateInput{Name: "Watchlist", Kind: "rss", URL: ts.URL + "/list.rss"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return list
}

type cancellingResolver struct {
	*stubTMDBResolver
	cancel context.CancelFunc
}

func (c *cancellingResolver) LookupByTMDBID(ctx context.Context, mediaType string, tmdbID int64) (*ResolvedMedia, error) {
	c.cancel()
	return nil, ctx.Err()
}

func TestSyncCutShortStillRecordsFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc, _, _ := openTestImportListsEnv(t, &cancellingResolver{stubTMDBResolver: twoMovieResolver(), cancel: cancel})
	list := newFeedList(t, svc, twoMovieFeed)

	if _, err := svc.SyncList(ctx, list.ID); err == nil {
		t.Fatal("SyncList succeeded, want an error for the interrupted sync")
	}
	got, err := svc.Get(context.Background(), list.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.LastError == "" || got.LastSyncedAt == "" {
		t.Fatalf("interrupted sync left no trace: last_error=%q last_synced_at=%q", got.LastError, got.LastSyncedAt)
	}
}

type cancelAfterLookupResolver struct {
	*stubTMDBResolver
	cancel context.CancelFunc
}

func (c *cancelAfterLookupResolver) LookupByTMDBID(ctx context.Context, mediaType string, tmdbID int64) (*ResolvedMedia, error) {
	hit, err := c.stubTMDBResolver.LookupByTMDBID(ctx, mediaType, tmdbID)
	if tmdbID == 157336 {
		c.cancel()
	}
	return hit, err
}

func TestSyncInterruptedOnLastItemIsNotReportedClean(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc, _, _ := openTestImportListsEnv(t, &cancelAfterLookupResolver{stubTMDBResolver: twoMovieResolver(), cancel: cancel})
	list := newFeedList(t, svc, twoMovieFeed)

	if _, err := svc.SyncList(ctx, list.ID); err == nil {
		t.Fatal("SyncList reported success for a sync that was cut short")
	}
	got, _ := svc.Get(context.Background(), list.ID)
	if got.LastError == "" {
		t.Fatalf("interrupted sync recorded as clean: %+v", got)
	}
}

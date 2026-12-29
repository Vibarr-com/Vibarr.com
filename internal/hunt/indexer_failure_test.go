package hunt

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

const failingIndexerKey = "FAILKEY-0123456789abcdef"

func newIndexerBackedEnv(t *testing.T, handler http.HandlerFunc) (*movies.Service, *Service, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	dbm, mov, _, _, h := newTestEnv(t, nil)
	idx := indexers.NewService(dbm, mov)
	if _, err := idx.Add(context.Background(), indexers.AddIndexerInput{Name: "Idx", Protocol: "newznab", BaseURL: srv.URL, APIKey: failingIndexerKey}); err != nil {
		t.Fatalf("add indexer: %v", err)
	}
	h.idx = idx
	return mov, h, &hits
}

// When every indexer answers a search with an error, the user is told so instead of "no releases found",
// and the automatic hunt stops instead of working through its whole list against a broken indexer.
func TestSearchReportsWhenEveryIndexerFailed(t *testing.T) {
	mov, h, hits := newIndexerBackedEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("upstream failure for apikey=" + failingIndexerKey))
	})
	ctx := context.Background()
	var ids [][2]int64
	for _, title := range []string{"Dune", "Arrival", "Sicario", "Prisoners"} {
		m, err := mov.AddMovie(ctx, movies.AddMovieInput{Title: title, Year: 2015})
		if err != nil {
			t.Fatalf("AddMovie: %v", err)
		}
		ids = append(ids, [2]int64{m.ID, m.Slots[0].ID})
	}

	_, err := h.SearchMovie(ctx, ids[0][0], ids[0][1])
	if err == nil {
		t.Fatal("search against a failing indexer reported no error")
	}
	if !strings.Contains(err.Error(), "HTTP 500") || strings.Contains(err.Error(), failingIndexerKey) {
		t.Fatalf("error %q should name the HTTP 500 and never the key", err)
	}

	rep, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: true, MaxItems: 4})
	if err != nil {
		t.Fatalf("AutoHunt: %v", err)
	}
	if rep.Searched != 1 || rep.Failed != 1 || len(rep.Items) != 1 || rep.Items[0].Outcome != "error" {
		t.Fatalf("auto hunt %+v, want one failed search and a stop once the indexer cools down", rep)
	}
	if strings.Contains(rep.Items[0].Reason, failingIndexerKey) {
		t.Fatalf("reason leaks the key: %q", rep.Items[0].Reason)
	}
	var stamped int
	if err := h.db.Main.QueryRow("SELECT COUNT(*) FROM slots WHERE COALESCE(last_searched_at, '') != ''").Scan(&stamped); err != nil {
		t.Fatal(err)
	}
	if stamped != 1 {
		t.Fatalf("%d slots marked as searched, want only the one that was searched", stamped)
	}

	hits.Store(0)
	rep, err = h.AutoHunt(ctx, AutoHuntOptions{DryRun: true, MaxItems: 4})
	if err != nil {
		t.Fatalf("AutoHunt: %v", err)
	}
	if !rep.Skipped || !strings.Contains(rep.SkipReason, "cooling down") || rep.Searched != 0 || hits.Load() != 0 {
		t.Fatalf("auto hunt while the only indexer cools down: %+v (%d requests)", rep, hits.Load())
	}
}

func TestSearchWithHealthyEmptyIndexerIsNotAnError(t *testing.T) {
	mov, h, _ := newIndexerBackedEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0"><channel><title>x</title></channel></rss>`))
	})
	ctx := context.Background()
	m, err := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Dune", Year: 2021})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}
	out, err := h.SearchMovie(ctx, m.ID, m.Slots[0].ID)
	if err != nil {
		t.Fatalf("empty but healthy search returned %v", err)
	}
	if len(out.Candidates) != 0 {
		t.Fatalf("got %d candidates from an empty feed", len(out.Candidates))
	}
}

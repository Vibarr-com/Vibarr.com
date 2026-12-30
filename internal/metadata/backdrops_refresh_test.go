package metadata_test

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
)

// The setup/login backdrop list is served to anonymous visitors. When the upstream lookup fails,
// each visitor must not trigger (and queue behind the shared rate limiter) a fresh pair of calls.
func TestTrendingBackdropsFailureIsSharedAndBrieflyRemembered(t *testing.T) {
	var upstream atomic.Int64
	c := newTestMetaClient(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
		upstream.Add(1)
		return jsonResp(http.StatusUnauthorized, `{"status_code":7}`), nil
	}))

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithCancel(context.Background())
			cancel() // a visitor that disconnects at once must not poison or repeat the refresh
			_ = c.TrendingBackdrops(ctx)
		}()
	}
	wg.Wait()
	if got := c.TrendingBackdrops(context.Background()); len(got) != 0 {
		t.Fatalf("expected no backdrops from a failing upstream, got %v", got)
	}
	if n := upstream.Load(); n != 2 {
		t.Fatalf("11 anonymous backdrop requests caused %d upstream calls, want one shared refresh (2 calls)", n)
	}
}

// A successful refresh is still cached and reused.
func TestTrendingBackdropsSuccessIsCached(t *testing.T) {
	var upstream atomic.Int64
	c := newTestMetaClient(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
		upstream.Add(1)
		return jsonResp(http.StatusOK, `{"results":[{"id":1,"title":"A","poster_path":"/p.jpg","backdrop_path":"/b.jpg"}]}`), nil
	}))
	first := c.TrendingBackdrops(context.Background())
	second := c.TrendingBackdrops(context.Background())
	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("expected one cached backdrop, got %v then %v", first, second)
	}
	if n := upstream.Load(); n != 2 {
		t.Fatalf("expected a single refresh (2 upstream calls), got %d", n)
	}
}

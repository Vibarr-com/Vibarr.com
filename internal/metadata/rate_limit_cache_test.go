package metadata

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRateLimitSaturationDoesNotPoisonNegativeCache(t *testing.T) {
	c := NewClient(nil, nil)

	// Force local rate-limiter saturation (> 3s wait).
	c.mu.Lock()
	c.lastCall = time.Now().Add(10 * time.Second)
	c.mu.Unlock()

	ctx := context.Background()
	if _, err := c.TVDetails(ctx, 1399); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited from TVDetails, got %v", err)
	}
	if _, err := c.TVSeason(ctx, 1399, 1); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited from TVSeason, got %v", err)
	}
	if _, err := c.RecommendationsFor(ctx, "movie", 550); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited from RecommendationsFor, got %v", err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.tvDetailCache) != 0 {
		t.Fatalf("expected tvDetailCache not poisoned on local rate limit, got %d entries", len(c.tvDetailCache))
	}
	if len(c.tvSeasonCache) != 0 {
		t.Fatalf("expected tvSeasonCache not poisoned on local rate limit, got %d entries", len(c.tvSeasonCache))
	}
	if len(c.cache) != 0 {
		t.Fatalf("expected search/recommendations cache not poisoned on local rate limit, got %d entries", len(c.cache))
	}
}

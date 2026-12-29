package ratelimit

import (
	"testing"
	"time"
)

func TestBucketsEvictionPreservesThrottledKeyAndTrueLRU(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	b := New(2, 0.01, 3)
	b.Now = func() time.Time { return now }

	// Exhaust "throttled" down to 0 tokens.
	if ok, _ := b.Allow("throttled"); !ok {
		t.Fatal("first allow failed")
	}
	if ok, _ := b.Allow("throttled"); !ok {
		t.Fatal("second allow failed")
	}
	if ok, _ := b.Allow("throttled"); ok {
		t.Fatal("expected throttled key to be rate-limited")
	}

	// Fill remaining slots with lightly-used keys (1 token remaining each).
	now = now.Add(time.Second)
	b.Allow("k1")
	now = now.Add(time.Second)
	b.Allow("k2")

	// Introducing a 4th key must evict the least-throttled/oldest key ("k1"), NOT "throttled"!
	now = now.Add(time.Second)
	b.Allow("k3")

	if ok, _ := b.Allow("throttled"); ok {
		t.Fatalf("throttled key was evicted and reset by fresh-key flood")
	}
	if _, exists := b.m["k1"]; exists {
		t.Fatalf("expected oldest least-throttled key k1 to be evicted first")
	}
	if _, exists := b.m["k2"]; !exists {
		t.Fatalf("expected newer key k2 to survive eviction ahead of older k1")
	}
}

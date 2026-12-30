package nntp

import (
	"testing"
	"time"
)

func TestLearnedLimitGrowsBackAfterQuietPeriod(t *testing.T) {
	clock := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	p := NewPool(ServerConfig{Host: "news.example.invalid", MaxConns: 4})
	p.now = func() time.Time { return clock }

	p.mu.Lock()
	p.open = 2
	p.learnLimitLocked()
	p.open = 0
	p.mu.Unlock()
	if _, allowed := p.Limits(); allowed != 2 {
		t.Fatalf("allowed after refusal = %d, want 2", allowed)
	}

	clock = clock.Add(time.Minute)
	p.mu.Lock()
	p.regrowLimitLocked()
	p.mu.Unlock()
	if _, allowed := p.Limits(); allowed != 2 {
		t.Fatalf("allowed one minute after refusal = %d, want 2", allowed)
	}

	for want := 3; want <= 4; want++ {
		clock = clock.Add(limitRegrowAfter)
		p.mu.Lock()
		p.regrowLimitLocked()
		p.mu.Unlock()
		if _, allowed := p.Limits(); allowed != want {
			t.Fatalf("allowed after quiet period = %d, want %d", allowed, want)
		}
	}

	clock = clock.Add(limitRegrowAfter)
	p.mu.Lock()
	p.regrowLimitLocked()
	p.mu.Unlock()
	if _, allowed := p.Limits(); allowed != 4 {
		t.Fatalf("allowed grew past the configured count: %d", allowed)
	}
}

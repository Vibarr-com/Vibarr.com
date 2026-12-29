// Package ratelimit provides a small bounded keyed token-bucket limiter.
package ratelimit

import (
	"math"
	"sync"
	"time"
)

type bucket struct {
	tokens float64
	last   time.Time
}

// Buckets is a set of token buckets keyed by caller-chosen strings. Each key starts full with
// Burst tokens and refills at Rate tokens per second. The table never holds more than MaxKeys
// entries: full (idle) buckets are dropped first, then the least recently used one.
type Buckets struct {
	mu      sync.Mutex
	burst   float64
	rate    float64
	maxKeys int
	m       map[string]*bucket
	Now     func() time.Time
}

// New returns a limiter allowing burst requests at once and rate requests per second after that.
func New(burst int, rate float64, maxKeys int) *Buckets {
	if burst < 1 {
		burst = 1
	}
	if rate <= 0 {
		rate = 1
	}
	if maxKeys < 1 {
		maxKeys = 10000
	}
	return &Buckets{burst: float64(burst), rate: rate, maxKeys: maxKeys, m: make(map[string]*bucket)}
}

func (b *Buckets) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

func (b *Buckets) refill(bk *bucket, now time.Time) {
	if el := now.Sub(bk.last).Seconds(); el > 0 {
		bk.tokens = math.Min(b.burst, bk.tokens+el*b.rate)
	}
	bk.last = now
}

// Allow takes one token for key. When none is left it reports false and the whole seconds to wait.
func (b *Buckets) Allow(key string) (bool, int) {
	if b == nil {
		return true, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	bk := b.m[key]
	if bk == nil {
		b.evictLocked(now)
		bk = &bucket{tokens: b.burst, last: now}
		b.m[key] = bk
	} else {
		b.refill(bk, now)
	}
	if bk.tokens >= 1 {
		bk.tokens--
		return true, 0
	}
	wait := int(math.Ceil((1 - bk.tokens) / b.rate))
	if wait < 1 {
		wait = 1
	}
	return false, wait
}

// Len reports how many keys are tracked.
func (b *Buckets) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.m)
}

func (b *Buckets) effectiveTokens(bk *bucket, now time.Time) float64 {
	if el := now.Sub(bk.last).Seconds(); el > 0 {
		return math.Min(b.burst, bk.tokens+el*b.rate)
	}
	return bk.tokens
}

func (b *Buckets) evictLocked(now time.Time) {
	if len(b.m) < b.maxKeys {
		return
	}
	var victimKey string
	var victimTokens float64
	var victimLast time.Time
	for k, bk := range b.m {
		toks := b.effectiveTokens(bk, now)
		if toks >= b.burst {
			delete(b.m, k)
			continue
		}
		// Prefer evicting the least-throttled bucket (highest remaining tokens), breaking ties by
		// oldest last-used timestamp, so fresh-key floods cannot reset an actively throttled key.
		if victimKey == "" || toks > victimTokens || (toks == victimTokens && bk.last.Before(victimLast)) {
			victimKey, victimTokens, victimLast = k, toks, bk.last
		}
	}
	if len(b.m) >= b.maxKeys && victimKey != "" {
		delete(b.m, victimKey)
	}
}

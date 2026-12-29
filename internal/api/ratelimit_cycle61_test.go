package api

import (
	"sync"
	"sync/atomic"
	"testing"
)

// Parallel attempts must not all pass before any failure is recorded.
func TestCycle61LoginLimiterAcquireIsAtomicUnderBurst(t *testing.T) {
	l := newLoginRateLimiter()
	var passed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _ := l.Acquire("203.0.113.7", "admin"); ok {
				passed.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := passed.Load(); got != ipMaxFailures {
		t.Fatalf("burst of 200 passed %d attempts, want exactly %d", got, ipMaxFailures)
	}
	if ok, wait := l.Acquire("203.0.113.7", "admin"); ok || wait < 1 {
		t.Fatalf("limit reached: want denied with Retry-After, got ok=%v wait=%d", ok, wait)
	}
}

func TestCycle61LoginLimiterResetAndForgive(t *testing.T) {
	l := newLoginRateLimiter()
	for i := 0; i < ipMaxFailures-1; i++ {
		if ok, _ := l.Acquire("198.51.100.1", ""); !ok {
			t.Fatalf("attempt %d denied too early", i)
		}
	}
	// Successful attempts are forgiven and never consume the budget.
	for i := 0; i < 5; i++ {
		if ok, _ := l.Acquire("198.51.100.1", ""); !ok {
			t.Fatal("forgiven attempt denied")
		}
		l.Forgive("198.51.100.1", "")
	}
	if ok, _ := l.Acquire("198.51.100.1", ""); !ok {
		t.Fatal("last budgeted attempt denied")
	}
	if ok, _ := l.Acquire("198.51.100.1", ""); ok {
		t.Fatal("budget exhausted: must deny")
	}
	l.Reset("198.51.100.1", "")
	if ok, _ := l.Acquire("198.51.100.1", ""); !ok {
		t.Fatal("Reset must clear the IP bucket")
	}
	// Another IP is unaffected (invite limiter is per-IP only).
	if ok, _ := l.Acquire("198.51.100.2", ""); !ok {
		t.Fatal("different IP must not be limited")
	}
}

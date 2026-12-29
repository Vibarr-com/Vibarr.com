package ratelimit

import (
	"fmt"
	"testing"
	"time"
)

func TestBucketsBurstThenRefill(t *testing.T) {
	now := time.Unix(1000, 0)
	b := New(3, 0.5, 100)
	b.Now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if ok, _ := b.Allow("k"); !ok {
			t.Fatalf("burst request %d denied", i)
		}
	}
	ok, wait := b.Allow("k")
	if ok || wait != 2 {
		t.Fatalf("fourth request: ok=%v wait=%d, want denied with 2s wait", ok, wait)
	}
	now = now.Add(2 * time.Second)
	if ok, _ := b.Allow("k"); !ok {
		t.Fatal("request after refill denied")
	}
	if ok, _ := b.Allow("other"); !ok {
		t.Fatal("separate key must have its own bucket")
	}
}

func TestBucketsStayBounded(t *testing.T) {
	now := time.Unix(1000, 0)
	b := New(2, 1, 50)
	b.Now = func() time.Time { return now }
	for i := 0; i < 500; i++ {
		b.Allow(fmt.Sprintf("k%d", i))
		now = now.Add(time.Millisecond)
	}
	if n := b.Len(); n > 50 {
		t.Fatalf("tracked keys = %d, want <= 50", n)
	}
}

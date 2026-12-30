package api

import (
	"testing"
	"time"
)

// rewindCoolOff moves every stored time back, as if d had passed.
func rewindCoolOff(c *publicIPCoolOff, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ent := range c.entries {
		ent.windowStart = ent.windowStart.Add(-d)
		ent.blockedTill = ent.blockedTill.Add(-d)
	}
}

func tripCoolOff(t *testing.T, c *publicIPCoolOff, ip string) int {
	t.Helper()
	for i := 0; i < 6; i++ {
		if ok, retry := c.Check(ip, 5); !ok {
			return retry
		}
	}
	t.Fatal("six calls against a limit of five were all allowed")
	return 0
}

func TestCoolOffStaleSessionAfterNormalUseIsNotBlocked(t *testing.T) {
	c := newPublicIPCoolOff()
	ip := "203.0.113.50"
	for i, limit := range []int{15, 10, 20, 20, 20, 20, 15} {
		if ok, _ := c.Check(ip, limit); !ok {
			t.Fatalf("call %d should be allowed", i+1)
		}
	}
	c.RecordFault(ip)
	if ok, retry := c.Check(ip, 20); !ok {
		t.Fatalf("one stale session after normal use blocked the viewer for %d s", retry)
	}
	for i := 0; i < 6; i++ {
		c.RecordFault(ip)
	}
	if ok, _ := c.Check(ip, 20); ok {
		t.Fatal("seven bad session requests in a minute must still be blocked")
	}
}

func TestCoolOffForgetsOldStrikes(t *testing.T) {
	c := newPublicIPCoolOff()
	ip := "203.0.113.51"
	if got := tripCoolOff(t, c, ip); got != 60 {
		t.Fatalf("first block = %d s, want 60", got)
	}
	rewindCoolOff(c, 2*time.Minute)
	if got := tripCoolOff(t, c, ip); got != 300 {
		t.Fatalf("second block right after the first = %d s, want 300", got)
	}
	rewindCoolOff(c, 24*time.Hour)
	if got := tripCoolOff(t, c, ip); got != 60 {
		t.Fatalf("block a day later = %d s, want 60", got)
	}
}

func TestCoolOffShortBlockEndsCleanly(t *testing.T) {
	c := newPublicIPCoolOff()
	c.SetPolicy(ExternalCoolOffPolicy{Enabled: true, MaxRequestsMin: 5, CoolOffSeconds: 30})
	ip := "203.0.113.52"
	if got := tripCoolOff(t, c, ip); got != 30 {
		t.Fatalf("first block = %d s, want 30", got)
	}
	rewindCoolOff(c, 31*time.Second)
	if ok, retry := c.Check(ip, 5); !ok {
		t.Fatalf("first call after the block ended was blocked again for %d s", retry)
	}
}

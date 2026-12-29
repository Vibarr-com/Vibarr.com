package api

import (
	"fmt"
	"testing"
)

func TestPublicIPCoolOffHardCapPreservesBlockedEntries(t *testing.T) {
	c := newPublicIPCoolOff()
	c.SetPolicy(ExternalCoolOffPolicy{
		Enabled:        true,
		MaxRequestsMin: 5,
		CoolOffSeconds: 120,
	})

	// Trigger a cool-off block on attacker IP.
	attacker := "203.0.113.10"
	for i := 0; i < 6; i++ {
		c.Check(attacker, 5)
	}
	if ok, _ := c.Check(attacker, 5); ok {
		t.Fatal("expected attacker IP to be blocked")
	}

	// Flood 5,000 distinct external IPs within the 15-minute window.
	for i := 0; i < 5000; i++ {
		ip := fmt.Sprintf("198.51.%d.%d", (i/250)%250, (i%250)+1)
		c.Check(ip, 20)
	}

	c.mu.Lock()
	count := len(c.entries)
	c.mu.Unlock()
	if count > 4096 {
		t.Fatalf("cool-off map exceeded hard cap: %d > 4096", count)
	}
	if ok, _ := c.Check(attacker, 5); ok {
		t.Fatal("fresh-IP flood evicted an actively blocked attacker IP")
	}
}

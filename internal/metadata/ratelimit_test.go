package metadata

import (
	"context"
	"testing"
	"time"
)

func TestRateLimitCapsForwardBooking(t *testing.T) {
	c := &Client{}
	// Seed lastCall far enough ahead that the next slot exceeds the 3s saturation ceiling.
	c.lastCall = time.Now().Add(4 * time.Second)
	before := c.lastCall
	if err := c.rateLimit(context.Background()); err == nil {
		t.Fatalf("expected saturated rateLimit to fail fast")
	}
	if !c.lastCall.Equal(before) {
		t.Fatalf("saturated rateLimit must not advance lastCall")
	}
}

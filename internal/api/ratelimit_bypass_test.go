package api

import (
	"fmt"
	"testing"
	"time"
)

// One IPv6 host owns every address in its /64, so hopping between them must not reset the
// per-client sign-in limit.
func TestLoginLimiterTreatsAnIPv6NetworkAsOneClient(t *testing.T) {
	l := newLoginRateLimiter()
	for i := 0; i < ipMaxFailures; i++ {
		if ok, _ := l.Acquire(fmt.Sprintf("2001:db8:aa:bb::%x", i+1), fmt.Sprintf("name%d", i)); !ok {
			t.Fatalf("attempt %d was refused early", i)
		}
	}
	if ok, _ := l.Acquire("2001:db8:aa:bb:ffff:ffff:ffff:1", "another"); ok {
		t.Error("a new address in the same /64 got a fresh allowance")
	}
	if ok, _ := l.Allow("2001:db8:aa:bb:1234::9", "another"); ok {
		t.Error("Allow gave a new address in the same /64 a fresh allowance")
	}
	if ok, _ := l.Acquire("2001:db8:aa:cc::1", "another"); !ok {
		t.Error("a different /64 was refused")
	}
	// IPv4 clients stay separate, and the IPv4-mapped form is the same client as the plain one.
	for i := 0; i < ipMaxFailures; i++ {
		l.RecordFailure("192.0.2.7", "")
	}
	if ok, _ := l.Allow("::ffff:192.0.2.7", ""); ok {
		t.Error("the IPv4-mapped form of a locked address was allowed")
	}
	if ok, _ := l.Allow("192.0.2.8", ""); !ok {
		t.Error("a neighbouring IPv4 address was refused")
	}
}

// A locked account stays locked while an attacker floods the limiter with other names and
// addresses: filling the table must push out idle entries, not the lock.
func TestLoginLockSurvivesAFloodOfOtherNamesAndAddresses(t *testing.T) {
	l := newLoginRateLimiter()
	now := time.Now()
	l.nowFunc = func() time.Time { return now }

	for i := 0; i < userMaxFailures; i++ {
		l.RecordFailure(fmt.Sprintf("198.51.%d.%d", i/250, i%250+1), "owner")
	}
	for i := 0; i < ipMaxFailures; i++ {
		l.RecordFailure("203.0.113.50", fmt.Sprintf("x%d", i))
	}
	if ok, _ := l.Allow("192.0.2.1", "owner"); ok {
		t.Fatal("account was not locked after the failure allowance")
	}

	now = now.Add(time.Minute)
	for i := 0; i < maxRLKeys+500; i++ {
		l.RecordFailure(fmt.Sprintf("10.%d.%d.%d", i/65536, (i/256)%256, i%256), fmt.Sprintf("junk%d", i))
	}
	if ok, _ := l.Allow("192.0.2.1", "owner"); ok {
		t.Error("flooding the limiter with other usernames unlocked the account")
	}
	if ok, _ := l.Allow("203.0.113.50", ""); ok {
		t.Error("flooding the limiter with other addresses unlocked the address")
	}
	if len(l.byUser) > maxRLKeys || len(l.byIP) > maxRLKeys {
		t.Errorf("limiter grew past its cap: %d names, %d addresses", len(l.byUser), len(l.byIP))
	}
}

package api

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	ipMaxFailures   = 10
	ipWindow        = 15 * time.Minute
	userMaxFailures = 20
	userWindow      = 60 * time.Minute
	maxRLKeys       = 10000
)

type rlBucket struct {
	failures []time.Time
	lastSeen time.Time
}

// loginRateLimiter enforces bounded per-IP and per-username sliding-window limits
// on authentication attempts without background goroutines. byCode holds the wrong-code counts:
// they are keyed apart from byUser so no sign-in name can fill another account's code limit.
type loginRateLimiter struct {
	mu      sync.Mutex
	byIP    map[string]*rlBucket
	byUser  map[string]*rlBucket
	byCode  map[string]*rlBucket
	nowFunc func() time.Time
}

func newLoginRateLimiter() *loginRateLimiter {
	return &loginRateLimiter{
		byIP:    make(map[string]*rlBucket),
		byUser:  make(map[string]*rlBucket),
		byCode:  make(map[string]*rlBucket),
		nowFunc: time.Now,
	}
}

// signInLimitName is the name an attempt is counted under. On a direct home-network connection
// it is empty, so only the per-address limit applies there and failed sign-ins from outside
// cannot close the limit for people at home.
func (s *Server) signInLimitName(r *http.Request, username string) string {
	if s.isDirectLocalLANRequest(r) {
		return ""
	}
	return username
}

func (l *loginRateLimiter) now() time.Time {
	if l.nowFunc != nil {
		return l.nowFunc()
	}
	return time.Now()
}

func capRLKey(s string) string {
	if len(s) <= 64 {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(sum[:16])
}

// normalizeRLIP returns the key failures from ip are counted under: the address itself for
// IPv4, the /64 for IPv6 (one host can use every address in its /64).
func normalizeRLIP(ip string) string {
	ip = strings.TrimSpace(ip)
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		if ip == "" || ip == "invalid IP" {
			return "invalid"
		}
		return capRLKey(ip)
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is6() {
		if p, err := addr.Prefix(64); err == nil {
			return p.String()
		}
	}
	return addr.String()
}

func normalizeRLUser(u string) string {
	s := strings.ToLower(strings.TrimSpace(u))
	if s == "" {
		return ""
	}
	return capRLKey(s)
}

func pruneBucket(b *rlBucket, cutoff time.Time) {
	kept := b.failures[:0]
	for _, ts := range b.failures {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	b.failures = kept
}

// evictIfFull makes room in a full table. Entries with no failure left inside window go first;
// if the table is still full, the entry with the fewest live failures goes (the longest idle one
// among equals). A locked entry is therefore the last to go, so filling the table with other
// names or addresses cannot lift a lock.
func evictIfFull(m map[string]*rlBucket, now time.Time, window time.Duration) {
	if len(m) < maxRLKeys {
		return
	}
	cutoff := now.Add(-window)
	var victim string
	var victimBucket *rlBucket
	for k, b := range m {
		pruneBucket(b, cutoff)
		if len(b.failures) == 0 {
			delete(m, k)
			continue
		}
		if victimBucket == nil || len(b.failures) < len(victimBucket.failures) ||
			(len(b.failures) == len(victimBucket.failures) && b.lastSeen.Before(victimBucket.lastSeen)) {
			victim, victimBucket = k, b
		}
	}
	if len(m) >= maxRLKeys && victimBucket != nil {
		delete(m, victim)
	}
}

// Allow checks whether an authentication attempt from ip (and optional username) is permitted.
// If denied, retryAfterSec is the minimum wait duration in seconds.
func (l *loginRateLimiter) Allow(ip, username string) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()

	ipKey := normalizeRLIP(ip)
	if b, ok := l.byIP[ipKey]; ok {
		pruneBucket(b, now.Add(-ipWindow))
		if len(b.failures) >= ipMaxFailures {
			wait := int(b.failures[0].Add(ipWindow).Sub(now).Seconds()) + 1
			if wait < 1 {
				wait = 1
			}
			return false, wait
		}
	}

	if uKey := normalizeRLUser(username); uKey != "" {
		if b, ok := l.byUser[uKey]; ok {
			pruneBucket(b, now.Add(-userWindow))
			if len(b.failures) >= userMaxFailures {
				wait := int(b.failures[0].Add(userWindow).Sub(now).Seconds()) + 1
				if wait < 1 {
					wait = 1
				}
				return false, wait
			}
		}
	}
	return true, 0
}

func (l *loginRateLimiter) RecordFailure(ip, username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()

	ipKey := normalizeRLIP(ip)
	b := l.byIP[ipKey]
	if b == nil {
		evictIfFull(l.byIP, now, ipWindow)
		b = &rlBucket{}
		l.byIP[ipKey] = b
	}
	pruneBucket(b, now.Add(-ipWindow))
	b.failures = append(b.failures, now)
	b.lastSeen = now

	if uKey := normalizeRLUser(username); uKey != "" {
		ub := l.byUser[uKey]
		if ub == nil {
			evictIfFull(l.byUser, now, userWindow)
			ub = &rlBucket{}
			l.byUser[uKey] = ub
		}
		pruneBucket(ub, now.Add(-userWindow))
		ub.failures = append(ub.failures, now)
		ub.lastSeen = now
	}
}

func (l *loginRateLimiter) Reset(ip, username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.byIP, normalizeRLIP(ip))
	if uKey := normalizeRLUser(username); uKey != "" {
		delete(l.byUser, uKey)
	}
}

// ForgiveAndResetUser undoes only the current attempt's IP/user acquisition and clears only the
// authenticated user's own per-username bucket. It deliberately leaves prior IP-level failures
// intact so signing into a second account on the same LAN IP cannot wipe failed guesses against
// another user (such as the owner).
func (l *loginRateLimiter) ForgiveAndResetUser(ip, acquireUser, resetUser string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ipKey := normalizeRLIP(ip)
	if b, ok := l.byIP[ipKey]; ok && len(b.failures) > 0 {
		b.failures = b.failures[:len(b.failures)-1]
		if len(b.failures) == 0 {
			delete(l.byIP, ipKey)
		}
	}
	if uKey := normalizeRLUser(acquireUser); uKey != "" {
		if b, ok := l.byUser[uKey]; ok && len(b.failures) > 0 {
			b.failures = b.failures[:len(b.failures)-1]
			if len(b.failures) == 0 {
				delete(l.byUser, uKey)
			}
		}
	}
	if rKey := normalizeRLUser(resetUser); rKey != "" {
		delete(l.byUser, rKey)
		delete(l.byCode, normalizeRLUser("2fa:"+strings.ToLower(strings.TrimSpace(resetUser))))
	}
}

// CheckUserLimit checks a dedicated per-username bucket (such as "2fa:<user>") without mutating it.
func (l *loginRateLimiter) CheckUserLimit(bucketKey string) (bool, int) {
	uKey := normalizeRLUser(bucketKey)
	if uKey == "" {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if b, ok := l.byCode[uKey]; ok {
		pruneBucket(b, now.Add(-userWindow))
		if len(b.failures) >= userMaxFailures {
			return false, retryAfter(b.failures[0].Add(userWindow), now)
		}
	}
	return true, 0
}

// RecordUserFailure records a per-username failure without modifying the IP bucket (used when
// a wrong 2FA code follows a valid password on a direct LAN connection).
func (l *loginRateLimiter) RecordUserFailure(bucketKey string) {
	uKey := normalizeRLUser(bucketKey)
	if uKey == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	ub := l.byCode[uKey]
	if ub == nil {
		evictIfFull(l.byCode, now, userWindow)
		ub = &rlBucket{}
		l.byCode[uKey] = ub
	}
	pruneBucket(ub, now.Add(-userWindow))
	ub.failures = append(ub.failures, now)
	ub.lastSeen = now
}

// Acquire atomically checks the limits AND records this attempt as a failure in one locked step,
// so a burst of parallel requests cannot all pass the check before the slow (bcrypt/TOTP) work
// records any failure. On success the caller clears the record with Reset (sign-in) or Forgive
// (one attempt only).
func (l *loginRateLimiter) Acquire(ip, username string) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()

	ipKey := normalizeRLIP(ip)
	uKey := normalizeRLUser(username)
	if b, ok := l.byIP[ipKey]; ok {
		pruneBucket(b, now.Add(-ipWindow))
		if len(b.failures) >= ipMaxFailures {
			return false, retryAfter(b.failures[0].Add(ipWindow), now)
		}
	}
	if uKey != "" {
		if b, ok := l.byUser[uKey]; ok {
			pruneBucket(b, now.Add(-userWindow))
			if len(b.failures) >= userMaxFailures {
				return false, retryAfter(b.failures[0].Add(userWindow), now)
			}
		}
	}
	l.recordLocked(ipKey, uKey, now)
	return true, 0
}

// Forgive removes the single most recent attempt Acquire recorded for ip/username.
func (l *loginRateLimiter) Forgive(ip, username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.byIP[normalizeRLIP(ip)]; b != nil && len(b.failures) > 0 {
		b.failures = b.failures[:len(b.failures)-1]
	}
	if uKey := normalizeRLUser(username); uKey != "" {
		if b := l.byUser[uKey]; b != nil && len(b.failures) > 0 {
			b.failures = b.failures[:len(b.failures)-1]
		}
	}
}

func (l *loginRateLimiter) recordLocked(ipKey, uKey string, now time.Time) {
	b := l.byIP[ipKey]
	if b == nil {
		evictIfFull(l.byIP, now, ipWindow)
		b = &rlBucket{}
		l.byIP[ipKey] = b
	}
	b.failures = append(b.failures, now)
	b.lastSeen = now
	if uKey != "" {
		ub := l.byUser[uKey]
		if ub == nil {
			evictIfFull(l.byUser, now, userWindow)
			ub = &rlBucket{}
			l.byUser[uKey] = ub
		}
		ub.failures = append(ub.failures, now)
		ub.lastSeen = now
	}
}

func retryAfter(until, now time.Time) int {
	wait := int(until.Sub(now).Seconds()) + 1
	if wait < 1 {
		wait = 1
	}
	return wait
}

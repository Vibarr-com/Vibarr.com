package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	// PasskeyCeremonyTTL is how long a passkey challenge stays valid after it is issued.
	PasskeyCeremonyTTL = 5 * time.Minute

	passkeyChallengeBytes = 32
	// maxPasskeyCeremonies bounds sign-in challenges; maxPasskeyRegistrations is separate room for
	// signed-in users adding a passkey, so anonymous sign-in requests can never use it up.
	maxPasskeyCeremonies          = 1024
	maxPasskeyRegistrations       = 64
	maxPasskeyCeremoniesPerClient = 8

	passkeyPurposeRegister = "register"
	passkeyPurposeLogin    = "login"
)

// ErrPasskeyCeremony means the challenge is unknown, expired, already used, or was issued to a
// different browser session. It depends only on the caller's own state, never on which
// credentials or accounts exist.
var ErrPasskeyCeremony = errors.New("passkey request expired or was already used — try again")

// passkeyCeremony is one issued challenge and everything fixed at the moment it was issued.
type passkeyCeremony struct {
	purpose   string
	challenge []byte
	rpID      string
	origin    string
	userID    int64
	binding   string
	client    string
	expiresAt time.Time
	seq       uint64
}

// passkeyCeremonyStore keeps outstanding challenges in memory. It never holds more than
// maxPasskeyCeremonies sign-in and maxPasskeyRegistrations registration entries, nor more than
// maxPasskeyCeremoniesPerClient for one client, so anonymous requests cannot grow it. A client at
// its limit loses its own oldest entry; when the store is full the client holding the most gives
// up its oldest, and a client's only challenge is never taken.
type passkeyCeremonyStore struct {
	mu      sync.Mutex
	entries map[string]*passkeyCeremony
	seq     uint64
	nowFunc func() time.Time
}

func (st *passkeyCeremonyStore) now() time.Time {
	if st.nowFunc != nil {
		return st.nowFunc()
	}
	return time.Now()
}

// ErrPasskeyBusy is returned when the pending ceremony store is at capacity and no client holds
// more than one challenge, so an anonymous flood cannot evict another user's active challenge.
var ErrPasskeyBusy = errors.New("too many passkey sign-ins are in progress; try again shortly")

// normalizeCeremonyClient folds IPv6 addresses to their /64 prefix so a single host rotating
// IPv6 interface identifiers cannot bypass maxPasskeyCeremoniesPerClient and evict other users.
func normalizeCeremonyClient(raw string) string {
	s := strings.TrimSpace(raw)
	prefix := ""
	if strings.HasPrefix(s, "client:") {
		prefix = "client:"
		s = strings.TrimSpace(strings.TrimPrefix(s, "client:"))
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		s = ap.Addr().String()
	}
	if addr, err := netip.ParseAddr(s); err == nil {
		addr = addr.Unmap()
		if addr.Is6() {
			if pfx, perr := addr.Prefix(64); perr == nil {
				return prefix + pfx.Masked().String()
			}
		}
		return prefix + addr.String()
	}
	return prefix + s
}

// issue records a new ceremony and returns its ID together with the fresh challenge.
func (st *passkeyCeremonyStore) issue(c passkeyCeremony) (string, []byte, error) {
	c.client = normalizeCeremonyClient(c.client)
	challenge := make([]byte, passkeyChallengeBytes)
	if _, err := rand.Read(challenge); err != nil {
		return "", nil, err
	}
	id, err := randomURLToken(18)
	if err != nil {
		return "", nil, err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	if st.entries == nil {
		st.entries = map[string]*passkeyCeremony{}
	}
	limit := maxPasskeyCeremonies
	if c.purpose == passkeyPurposeRegister {
		limit = maxPasskeyRegistrations
	}
	pool := 0
	held := map[string]int{}
	oldestOf := map[string]string{}
	for key, ent := range st.entries {
		if !now.Before(ent.expiresAt) {
			delete(st.entries, key)
			continue
		}
		if (ent.purpose == passkeyPurposeRegister) != (c.purpose == passkeyPurposeRegister) {
			continue
		}
		pool++
		held[ent.client]++
		if prev, ok := oldestOf[ent.client]; !ok || ent.seq < st.entries[prev].seq {
			oldestOf[ent.client] = key
		}
	}
	if held[c.client] >= maxPasskeyCeremoniesPerClient {
		delete(st.entries, oldestOf[c.client])
	} else if pool >= limit {
		busiest, found := "", false
		for client, n := range held {
			if n < 2 || n <= held[c.client] {
				continue
			}
			if !found || n > held[busiest] ||
				(n == held[busiest] && st.entries[oldestOf[client]].seq < st.entries[oldestOf[busiest]].seq) {
				busiest, found = client, true
			}
		}
		if !found {
			return "", nil, ErrPasskeyBusy
		}
		delete(st.entries, oldestOf[busiest])
	}
	st.seq++
	c.challenge = challenge
	c.expiresAt = now.Add(PasskeyCeremonyTTL)
	c.seq = st.seq
	st.entries[id] = &c
	return id, challenge, nil
}

// take removes and returns the ceremony with this ID. A challenge is single use: whatever the
// outcome of the attempt that presents it, it is gone afterwards.
func (st *passkeyCeremonyStore) take(id, purpose, binding string) (*passkeyCeremony, error) {
	st.mu.Lock()
	ent, ok := st.entries[id]
	delete(st.entries, id)
	now := st.now()
	st.mu.Unlock()
	if !ok || !now.Before(ent.expiresAt) || ent.purpose != purpose || binding == "" ||
		subtle.ConstantTimeCompare([]byte(ent.binding), []byte(binding)) != 1 {
		return nil, ErrPasskeyCeremony
	}
	return ent, nil
}

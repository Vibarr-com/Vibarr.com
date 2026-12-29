package api

import (
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

const (
	watchSessionIdleTTL = 45 * time.Second
	maxWatchSessions    = 4096
)

type watchSessionKey struct {
	userID   int64
	deviceID int64
	item     string
}

// watchSession is one viewer playing one item: every HTTP request of that playback (range
// requests, seeks, probes) shares the single stream slot the session holds.
type watchSession struct {
	refs    int
	gen     uint64
	timer   *time.Timer
	release func()
}

type watchSessionTable struct {
	mu   sync.Mutex
	m    map[watchSessionKey]*watchSession
	idle time.Duration
}

func (t *watchSessionTable) idleTTL() time.Duration {
	if t.idle > 0 {
		return t.idle
	}
	return watchSessionIdleTTL
}

// joinLocked adds a request to an existing session.
func (t *watchSessionTable) joinLocked(sess *watchSession) {
	sess.refs++
	sess.gen++
	if sess.timer != nil {
		sess.timer.Stop()
		sess.timer = nil
	}
}

// reapIdleForDeviceLocked drops sessions of the same viewer that no request is using, so moving
// to another item frees the slot at once instead of after the idle grace period.
func (t *watchSessionTable) reapIdleForDeviceLocked(key watchSessionKey) []func() {
	var out []func()
	for k, sess := range t.m {
		if k.userID != key.userID || k.deviceID != key.deviceID || k == key || sess.refs > 0 {
			continue
		}
		if sess.timer != nil {
			sess.timer.Stop()
			sess.timer = nil
		}
		sess.gen++
		delete(t.m, k)
		out = append(out, sess.release)
	}
	return out
}

// acquireWatchSession counts concurrent streams per viewer session (user, device, item) rather
// than per HTTP request. A session keeps its slot for a short idle grace after its last request.
func (s *Server) acquireWatchSession(u *auth.User, deviceID int64, item string) (func(), bool) {
	if u == nil {
		return nil, false
	}
	t := &s.watchSessions
	key := watchSessionKey{userID: u.ID, deviceID: deviceID, item: item}

	t.mu.Lock()
	if t.m == nil {
		t.m = make(map[watchSessionKey]*watchSession)
	}
	if sess, ok := t.m[key]; ok {
		t.joinLocked(sess)
		t.mu.Unlock()
		return t.releaser(key, sess), true
	}
	freed := t.reapIdleForDeviceLocked(key)
	if len(freed) > 0 {
		t.mu.Unlock()
		for _, rel := range freed {
			rel()
		}
		t.mu.Lock()
		if sess, ok := t.m[key]; ok {
			t.joinLocked(sess)
			t.mu.Unlock()
			return t.releaser(key, sess), true
		}
	}
	if len(t.m) >= maxWatchSessions {
		t.mu.Unlock()
		return nil, false
	}
	// Hold t.mu across slot acquisition so simultaneous initial range requests for the same
	// (user, device, item) serialize cleanly and share one slot instead of racing on a 1-slot cap.
	release, ok := s.acquirePlayerStreamSlot(u)
	if !ok {
		t.mu.Unlock()
		return nil, false
	}
	sess := &watchSession{refs: 1, release: release}
	t.m[key] = sess
	t.mu.Unlock()
	return t.releaser(key, sess), true
}

func (t *watchSessionTable) releaser(key watchSessionKey, sess *watchSession) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			sess.refs--
			if sess.refs > 0 {
				return
			}
			sess.gen++
			gen := sess.gen
			sess.timer = time.AfterFunc(t.idleTTL(), func() {
				t.mu.Lock()
				cur, ok := t.m[key]
				if !ok || cur != sess || sess.refs > 0 || sess.gen != gen {
					t.mu.Unlock()
					return
				}
				delete(t.m, key)
				t.mu.Unlock()
				sess.release()
			})
		})
	}
}

// activeWatchSessions reports how many sessions currently hold a stream slot.
func (s *Server) activeWatchSessions() int {
	s.watchSessions.mu.Lock()
	defer s.watchSessions.mu.Unlock()
	return len(s.watchSessions.m)
}

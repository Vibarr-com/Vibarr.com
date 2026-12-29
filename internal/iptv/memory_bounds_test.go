package iptv

import (
	"testing"
	"time"
)

func TestForgetSourceDropsIdleLocksAndAttempts(t *testing.T) {
	s := NewService(nil, t.TempDir())
	s.lockFor("epg:7")
	s.lockFor("playlist:7")
	s.attemptMu.Lock()
	s.lastAttempt["epg:7"] = time.Now()
	s.lastAttempt["playlist:7"] = time.Now()
	s.attemptMu.Unlock()

	s.forgetSource(epgKind, 7)

	s.lockMu.Lock()
	_, epgLock := s.syncLocks["epg:7"]
	_, plLock := s.syncLocks["playlist:7"]
	s.lockMu.Unlock()
	s.attemptMu.Lock()
	_, epgAttempt := s.lastAttempt["epg:7"]
	_, plAttempt := s.lastAttempt["playlist:7"]
	s.attemptMu.Unlock()
	if epgLock || epgAttempt {
		t.Fatalf("deleted EPG source left memory behind: lock=%v attempt=%v", epgLock, epgAttempt)
	}
	if !plLock || !plAttempt {
		t.Fatalf("other sources must be untouched: lock=%v attempt=%v", plLock, plAttempt)
	}

	// A sync still holding its lock keeps the mutex so it can finish safely.
	busy := s.lockFor("playlist:7")
	busy.Lock()
	s.forgetSource(playlistKind, 7)
	s.lockMu.Lock()
	_, still := s.syncLocks["playlist:7"]
	s.lockMu.Unlock()
	busy.Unlock()
	if !still {
		t.Fatalf("a running sync's lock must not be dropped")
	}
}

func TestReleaseBurstMemoryOnlyForLargeGuides(t *testing.T) {
	if releaseBurstMemory(epgBurstReleaseThreshold - 1) {
		t.Fatal("small guides must not force a heap release")
	}
	if !releaseBurstMemory(epgBurstReleaseThreshold) {
		t.Fatal("large guides must release burst memory")
	}
}

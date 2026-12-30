package player

import (
	"errors"
	"testing"
	"time"
)

func TestLiveTranscoderReserveEnforcesPerRequestMaxStreams(t *testing.T) {
	mgr := NewLiveTranscodeManager(LiveManagerConfig{
		BaseDir:     t.TempDir(),
		MaxSessions: 8,
		MaxPerUser:  3,
	})
	t.Cleanup(mgr.Shutdown)

	// Member restricted to 1 stream: first HLS session succeeds.
	s1, err := mgr.reserve("hls", LiveStartRequest{
		UserID:     42,
		Username:   "member",
		AbsPath:    "/media/movie-a.mkv",
		MaxStreams: 1,
	})
	if err != nil {
		t.Fatalf("first reserve: %v", err)
	}
	s1.lastTouch.Store(time.Now().UnixNano())
	s1.reserved = false

	// Second distinct file for the same member must be rejected by MaxStreams=1 (even though MaxPerUser=3).
	if _, err := mgr.reserve("hls", LiveStartRequest{
		UserID:     42,
		Username:   "member",
		AbsPath:    "/media/movie-b.mkv",
		MaxStreams: 1,
	}); !errors.Is(err, ErrTooManyUserSessions) {
		t.Fatalf("second reserve exceeding MaxStreams=1 = %v, want %v", err, ErrTooManyUserSessions)
	}

	// Owner (MaxStreams=0) falls back to server MaxPerUser=3 and can hold two active sessions.
	o1, err := mgr.reserve("hls", LiveStartRequest{UserID: 1, Username: "owner", AbsPath: "/media/movie-a.mkv", MaxStreams: 0})
	if err != nil {
		t.Fatalf("owner first reserve: %v", err)
	}
	o1.lastTouch.Store(time.Now().UnixNano())
	o1.reserved = false
	if _, err := mgr.reserve("hls", LiveStartRequest{UserID: 1, Username: "owner", AbsPath: "/media/movie-b.mkv", MaxStreams: 0}); err != nil {
		t.Fatalf("owner second reserve: %v", err)
	}
}

func TestStopUserSessionsStopsOnlyTargetUser(t *testing.T) {
	mgr := NewLiveTranscodeManager(LiveManagerConfig{
		BaseDir:     t.TempDir(),
		MaxSessions: 8,
		MaxPerUser:  3,
	})
	t.Cleanup(mgr.Shutdown)

	u1a, err := mgr.reserve("hls", LiveStartRequest{UserID: 10, Username: "member1", AbsPath: "/media/a.mkv"})
	if err != nil {
		t.Fatal(err)
	}
	u1a.reserved = false
	u1b, err := mgr.reserve("fmp4", LiveStartRequest{UserID: 10, Username: "member1", AbsPath: "/media/b.mkv"})
	if err != nil {
		t.Fatal(err)
	}
	u1b.reserved = false
	u2, err := mgr.reserve("hls", LiveStartRequest{UserID: 20, Username: "member2", AbsPath: "/media/c.mkv"})
	if err != nil {
		t.Fatal(err)
	}
	u2.reserved = false

	if stopped := mgr.StopUserSessions(10); stopped != 2 {
		t.Fatalf("StopUserSessions(10) = %d, want 2", stopped)
	}
	active := mgr.ListActiveSessions()
	if len(active) != 1 || active[0].UserID != 20 {
		t.Fatalf("remaining active sessions = %+v, want only user 20", active)
	}
}

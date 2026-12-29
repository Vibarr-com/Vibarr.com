package ondemand

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestManagerStopUserAndAllSessionsAndPerUserCap(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	mgr, err := NewManager(ManagerDeps{
		DB:               dbm,
		ResolveCacheRoot: func() string { return dir },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Shutdown)

	// Seed active sessions for two non-owner users.
	mgr.mu.Lock()
	mgr.sessions["s1"] = &ActiveSession{ID: "s1", UserID: 10, Username: "alice", Source: StreamSource{ID: 101}, CreatedAt: time.Now()}
	mgr.sessions["s2"] = &ActiveSession{ID: "s2", UserID: 20, Username: "bob", Source: StreamSource{ID: 102}, CreatedAt: time.Now()}
	mgr.mu.Unlock()

	// Per-user cap blocks user 10 from opening a second distinct stream even though global cap is 3.
	_, err = mgr.OpenSession(ctx, StartParams{
		UserID:     10,
		Username:   "alice",
		IsOwner:    false,
		CanStream:  true,
		MaxPerUser: 1,
		Source:     StreamSource{ID: 103, Protocol: "usenet"},
	})
	if !errors.Is(err, ErrTooManyOnDemandStreams) {
		t.Fatalf("OpenSession exceeding per-user cap = %v, want ErrTooManyOnDemandStreams", err)
	}

	// StopUserSessions terminates only user 10's session and leaves user 20 untouched.
	if stopped := mgr.StopUserSessions(10); stopped != 1 {
		t.Fatalf("StopUserSessions(10) = %d, want 1", stopped)
	}
	if _, err := mgr.GetSession("s1", 10, false); !errors.Is(err, ErrStreamNotFound) {
		t.Fatalf("expected s1 stopped, got %v", err)
	}
	if _, err := mgr.GetSession("s2", 20, false); err != nil {
		t.Fatalf("expected s2 still active, got %v", err)
	}

	// StopAllSessions clears all remaining sessions.
	if stopped := mgr.StopAllSessions(); stopped != 1 {
		t.Fatalf("StopAllSessions() = %d, want 1", stopped)
	}
	if len(mgr.ListSessions(ctx, 0, true)) != 0 {
		t.Fatal("expected 0 active sessions after StopAllSessions")
	}
}

func TestListSessionsRedactsNonOwnerFieldsAndTracksTorrentActivity(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	mgr, err := NewManager(ManagerDeps{
		DB:               dbm,
		ResolveCacheRoot: func() string { return dir },
		CheckVPN: func(context.Context) VPNStatusSnapshot {
			return VPNStatusSnapshot{Connected: true, Status: "connected", PublicIP: "198.51.100.44", Country: "NL"}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Shutdown)

	if mgr.HasActiveTorrentSession() {
		t.Fatal("expected HasActiveTorrentSession=false with no sessions")
	}
	mgr.mu.Lock()
	mgr.sessions["s-bt"] = &ActiveSession{
		ID:        "s-bt",
		UserID:    10,
		Username:  "alice",
		FileName:  "Secret.Release.2026.2160p.mkv",
		Source:    StreamSource{ID: 55, Protocol: "torrent", ReleaseTitle: "Secret.Release.2026.2160p-GRP"},
		CreatedAt: time.Now(),
	}
	mgr.mu.Unlock()

	if !mgr.HasActiveTorrentSession() {
		t.Fatal("expected HasActiveTorrentSession=true with torrent session")
	}

	// Non-owner sees their session, but VPN IP/country and internal release/protocol fields are redacted.
	memberList := mgr.ListSessions(ctx, 10, false)
	if len(memberList) != 1 {
		t.Fatalf("member ListSessions len = %d, want 1", len(memberList))
	}
	got := memberList[0]
	if got.VPN.PublicIP != "" || got.VPN.Country != "" {
		t.Fatalf("expected non-owner VPN IP/country redacted, got %+v", got.VPN)
	}
	if got.ReleaseTitle != "" || got.FileName != "" || got.Protocol != "" {
		t.Fatalf("expected non-owner release/file/protocol redacted, got release=%q file=%q proto=%q", got.ReleaseTitle, got.FileName, got.Protocol)
	}

	// Owner still receives full diagnostics.
	ownerList := mgr.ListSessions(ctx, 1, true)
	if len(ownerList) != 1 || ownerList[0].VPN.PublicIP != "198.51.100.44" || ownerList[0].Protocol != "torrent" {
		t.Fatalf("expected owner to see full diagnostics, got %+v", ownerList)
	}
}

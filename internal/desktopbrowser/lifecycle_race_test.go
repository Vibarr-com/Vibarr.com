package desktopbrowser

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestStopIfActiveGenIgnoresStaleTimerAfterReconnect(t *testing.T) {
	m := NewManager(t.TempDir())
	bp := &browserProc{done: make(chan struct{})}

	m.sessMu.Lock()
	m.active = bp
	m.idleTimerGen = 1
	m.idleTimer = time.NewTimer(time.Hour)
	m.sessMu.Unlock()

	// Simulate ensureSession cancelling the idle timer for a reconnecting tab (before ws attaches).
	m.sessMu.Lock()
	m.idleTimer.Stop()
	m.idleTimer = nil
	m.idleTimerGen++
	m.sessMu.Unlock()

	// Stale callback from generation 1 must NOT close the reconnecting session.
	m.stopIfActiveGen(bp, 1)

	select {
	case <-bp.done:
		t.Fatal("stale idle timer closed active session after reconnect")
	default:
	}

	// Matching current generation with no client DOES close the session.
	m.sessMu.Lock()
	curGen := m.idleTimerGen
	m.sessMu.Unlock()
	m.stopIfActiveGen(bp, curGen)

	select {
	case <-bp.done:
	default:
		t.Fatal("expected current idle timer generation to close idle session")
	}
}

func TestCleanProfileLocksForPIDAndPreLaunchCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX SingletonLock symlinks do not apply on Windows")
	}
	dir := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, "SingletonLock")

	// 1. Late exit of an older PID must NOT delete a lock owned by a newer session's PID.
	if err := os.Symlink(fmt.Sprintf("%s-%d", host, os.Getpid()), lockPath); err != nil {
		t.Fatal(err)
	}
	cleanProfileLocksForPID(dir, os.Getpid()+1)
	if _, err := os.Lstat(lockPath); err != nil {
		t.Fatalf("cleanProfileLocksForPID deleted lock owned by a different PID: %v", err)
	}

	// 2. Exit of the owning PID removes its own lock.
	cleanProfileLocksForPID(dir, os.Getpid())
	if _, err := os.Lstat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("expected cleanProfileLocksForPID to remove lock owned by exiting PID, err=%v", err)
	}

	// 3. Pre-launch cleanStaleProfileLocks removes stale locks even if the PID was reused after restart.
	if err := os.Symlink(fmt.Sprintf("%s-%d", host, os.Getpid()), lockPath); err != nil {
		t.Fatal(err)
	}
	if err := cleanStaleProfileLocks(dir); err != nil {
		t.Fatalf("cleanStaleProfileLocks returned unexpected error for stale lock: %v", err)
	}
	if _, err := os.Lstat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("expected pre-launch cleanStaleProfileLocks to remove stale lock, err=%v", err)
	}

	// 4. Live SingletonSocket listener must prevent lock removal and report profile in use.
	sockDir, err := os.MkdirTemp("/tmp", "vb-sock-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "s")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen unix: %v", err)
	}
	defer ln.Close()
	if err := os.Symlink(sockPath, filepath.Join(dir, "SingletonSocket")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fmt.Sprintf("%s-%d", host, os.Getpid()), lockPath); err != nil {
		t.Fatal(err)
	}
	if err := cleanStaleProfileLocks(dir); err == nil {
		t.Fatal("expected cleanStaleProfileLocks to refuse removing locks while SingletonSocket is live")
	}
	if _, err := os.Lstat(lockPath); err != nil {
		t.Fatalf("SingletonLock was removed while SingletonSocket was live: %v", err)
	}

	// Once the listener closes, the stale socket & lock are cleaned cleanly.
	_ = ln.Close()
	if err := cleanStaleProfileLocks(dir); err != nil {
		t.Fatalf("expected cleanStaleProfileLocks to succeed after listener closed, got %v", err)
	}
	if _, err := os.Lstat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("expected stale SingletonLock removed after listener closed, err=%v", err)
	}
}

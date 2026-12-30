package db

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLockConfigDirRefusesSecondHolderAndNamesItsPID(t *testing.T) {
	dir := t.TempDir()
	release, err := LockConfigDir(dir)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}

	_, err = LockConfigDir(dir)
	if !errors.Is(err, ErrConfigDirInUse) {
		t.Fatalf("second lock on a held config folder: got %v, want ErrConfigDirInUse", err)
	}
	if want := "PID " + strconv.Itoa(os.Getpid()); !strings.Contains(err.Error(), want) {
		t.Errorf("error %q should name the holder (%s)", err, want)
	}
	if !strings.Contains(err.Error(), dir) {
		t.Errorf("error %q should name the config folder", err)
	}

	// Releasing (or the holder exiting) frees the folder for the next process.
	release()
	release2, err := LockConfigDir(dir)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	release2()
}

func TestLockConfigDirCreatesMissingFolder(t *testing.T) {
	dir := t.TempDir() + "/nested/config"
	release, err := LockConfigDir(dir)
	if err != nil {
		t.Fatalf("lock in a folder that does not exist yet: %v", err)
	}
	defer release()
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("config folder was not created: %v", err)
	}
}

func TestStartWaitsForAHolderThatIsShuttingDown(t *testing.T) {
	dir := t.TempDir()
	old, err := LockConfigDirWait(dir, 0, 0, nil)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	old.MarkStopping()
	go func() {
		time.Sleep(400 * time.Millisecond)
		old.Release()
	}()

	var toldHolder string
	var toldStopping bool
	start := time.Now()
	next, err := LockConfigDirWait(dir, 0, 10*time.Second, func(holder string, stopping bool) {
		toldHolder, toldStopping = holder, stopping
	})
	waited := time.Since(start)
	if err != nil {
		t.Fatalf("a start right behind a stop must wait for the folder, got: %v", err)
	}
	defer next.Release()
	if waited < 300*time.Millisecond {
		t.Fatalf("took the folder after %v, before the old process released it", waited)
	}
	if !toldStopping || !strings.Contains(toldHolder, "PID "+strconv.Itoa(os.Getpid())) {
		t.Fatalf("the wait notice should name the holder and say it is stopping, got %q stopping=%v", toldHolder, toldStopping)
	}
	if pid, stopping := readLockOwner(dir + "/" + instanceLockFilename); pid != os.Getpid() || stopping {
		t.Fatalf("the new holder should have rewritten the lock file, got pid=%d stopping=%v", pid, stopping)
	}
}

func TestStartGivesUpOnARunningHolderAfterAShortWaitAndNamesIt(t *testing.T) {
	dir := t.TempDir()
	held, err := LockConfigDirWait(dir, 0, 0, nil)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	defer held.Release()

	start := time.Now()
	_, err = LockConfigDirWait(dir, 300*time.Millisecond, time.Minute, nil)
	waited := time.Since(start)
	var inUse *ConfigDirInUseError
	if !errors.As(err, &inUse) || !errors.Is(err, ErrConfigDirInUse) {
		t.Fatalf("got %v, want a config-folder-in-use error", err)
	}
	if inUse.Stopping || inUse.PID != os.Getpid() {
		t.Fatalf("holder reported as pid=%d stopping=%v", inUse.PID, inUse.Stopping)
	}
	if waited < 300*time.Millisecond || waited > 5*time.Second {
		t.Fatalf("waited %v for a running holder, want about 300 ms", waited)
	}
	if !strings.Contains(err.Error(), "is running with "+dir) {
		t.Errorf("error %q should say the holder is running and name the folder", err)
	}
}

func TestStartSaysSoWhenTheHolderNeverFinishesShuttingDown(t *testing.T) {
	dir := t.TempDir()
	held, err := LockConfigDirWait(dir, 0, 0, nil)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	defer held.Release()
	held.MarkStopping()

	_, err = LockConfigDirWait(dir, 0, 300*time.Millisecond, nil)
	var inUse *ConfigDirInUseError
	if !errors.As(err, &inUse) || !inUse.Stopping {
		t.Fatalf("got %v, want an in-use error for a holder that is shutting down", err)
	}
	if !strings.Contains(err.Error(), "still shutting down") || !strings.Contains(err.Error(), "PID "+strconv.Itoa(os.Getpid())) {
		t.Errorf("error %q should say who is still shutting down", err)
	}
}

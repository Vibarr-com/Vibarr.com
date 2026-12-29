//go:build !windows

package db

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const crashHelperDirEnv = "VIBARR_TEST_CRASH_HELPER_DIR"

// Runs only as the child of TestKilledMidWriteLeavesAFolderThatStartsClean: it holds the folder and
// commits rows until it is killed, printing each row number once its commit has returned.
func TestCrashHelperWritesUntilKilled(t *testing.T) {
	dir := os.Getenv(crashHelperDirEnv)
	if dir == "" {
		t.Skip("helper process only")
	}
	if _, err := LockConfigDirWait(dir, 0, 0, nil); err != nil {
		fmt.Println("lock:", err)
		os.Exit(3)
	}
	m, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		fmt.Println("open:", err)
		os.Exit(3)
	}
	if _, err := m.Main.Exec("CREATE TABLE IF NOT EXISTS crash_probe (n INTEGER PRIMARY KEY, pad TEXT)"); err != nil {
		fmt.Println("create:", err)
		os.Exit(3)
	}
	pad := strings.Repeat("x", 4000)
	for n := 1; ; n++ {
		if _, err := m.Main.Exec("INSERT INTO crash_probe (n, pad) VALUES (?, ?)", n, pad); err != nil {
			fmt.Println("insert:", err)
			os.Exit(3)
		}
		fmt.Println(n)
	}
}

func TestKilledMidWriteLeavesAFolderThatStartsClean(t *testing.T) {
	dir := t.TempDir()
	child := exec.Command(os.Args[0], "-test.run=^TestCrashHelperWritesUntilKilled$")
	child.Env = append(os.Environ(), crashHelperDirEnv+"="+dir)
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	childPID := child.Process.Pid

	acked, killed := 0, false
	lines := bufio.NewScanner(out)
	for lines.Scan() {
		n, err := strconv.Atoi(strings.TrimSpace(lines.Text()))
		if err != nil {
			if !killed {
				t.Logf("helper: %s", lines.Text())
			}
			continue
		}
		acked = n
		if n >= 200 && !killed {
			killed = true
			_ = child.Process.Kill()
		}
	}
	_ = child.Wait()
	if !killed {
		t.Fatalf("the helper stopped by itself after %d rows", acked)
	}

	lockPath := filepath.Join(dir, instanceLockFilename)
	if pid, _ := readLockOwner(lockPath); pid != childPID {
		t.Fatalf("lock file names PID %d, want the killed process %d", pid, childPID)
	}
	start := time.Now()
	lock, err := LockConfigDirWait(dir, 0, 0, nil)
	if err != nil {
		t.Fatalf("the lock of a killed process must not block the next start: %v", err)
	}
	defer lock.Release()
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("taking over the folder of a killed process took %v", took)
	}
	if pid, _ := readLockOwner(lockPath); pid != os.Getpid() {
		t.Fatalf("lock file names PID %d after the takeover, want %d", pid, os.Getpid())
	}

	m, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("open after a kill mid-write: %v", err)
	}
	defer m.Close()
	var verdict string
	if err := m.Main.QueryRow("PRAGMA integrity_check").Scan(&verdict); err != nil || verdict != "ok" {
		t.Fatalf("integrity check after a kill mid-write: %q, %v", verdict, err)
	}
	var count, highest int
	if err := m.Main.QueryRow("SELECT COUNT(*), COALESCE(MAX(n), 0) FROM crash_probe").Scan(&count, &highest); err != nil {
		t.Fatal(err)
	}
	if count != highest {
		t.Fatalf("%d rows but the highest is %d: rows are missing in the middle", count, highest)
	}
	if highest < acked {
		t.Fatalf("the last confirmed write was row %d, only %d survived the kill", acked, highest)
	}
}

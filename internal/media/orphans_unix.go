//go:build !windows

package media

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/procutil"
)

type runningProcess struct {
	pid  int
	args []string // argv when the platform exposes it split
	line string   // whole command line otherwise
}

// KillOrphanedEncoders stops ffmpeg processes that are still writing to one of the given temp files after
// the server that started them died without cleaning up. A process is only touched when it is an ffmpeg
// whose output argument is exactly one of those paths, so encoders started by anything else are left alone.
// It returns how many processes were stopped.
func KillOrphanedEncoders(ctx context.Context, tmpPaths []string) int {
	if len(tmpPaths) == 0 {
		return 0
	}
	targets := make(map[string]struct{}, len(tmpPaths))
	for _, p := range tmpPaths {
		targets["file:"+p] = struct{}{}
	}
	killed := []int{}
	for _, proc := range listProcesses(ctx) {
		if proc.pid == os.Getpid() || !writesToAny(proc, targets) {
			continue
		}
		if syscall.Kill(proc.pid, syscall.SIGKILL) == nil {
			killed = append(killed, proc.pid)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for _, pid := range killed {
		for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	}
	return len(killed)
}

func writesToAny(proc runningProcess, targets map[string]struct{}) bool {
	if len(proc.args) > 0 {
		if !strings.HasPrefix(filepath.Base(proc.args[0]), "ffmpeg") {
			return false
		}
		_, ok := targets[proc.args[len(proc.args)-1]]
		return ok
	}
	exe, _, _ := strings.Cut(proc.line, " ")
	if !strings.HasPrefix(filepath.Base(exe), "ffmpeg") {
		return false
	}
	for t := range targets {
		if strings.HasSuffix(proc.line, " "+t) {
			return true
		}
	}
	return false
}

func listProcesses(ctx context.Context) []runningProcess {
	if runtime.GOOS == "linux" {
		return listProcFS()
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, "ps", "-axww", "-o", "pid=,args=")
	procutil.Configure(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	procs := []runningProcess{}
	for _, line := range strings.Split(string(out), "\n") {
		pidStr, rest, ok := strings.Cut(strings.TrimLeft(line, " "), " ")
		if !ok {
			continue
		}
		if pid, err := strconv.Atoi(pidStr); err == nil && pid > 1 {
			procs = append(procs, runningProcess{pid: pid, line: strings.TrimLeft(rest, " ")})
		}
	}
	return procs
}

func listProcFS() []runningProcess {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	procs := []runningProcess{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || len(raw) == 0 {
			continue
		}
		procs = append(procs, runningProcess{pid: pid, args: strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")})
	}
	return procs
}

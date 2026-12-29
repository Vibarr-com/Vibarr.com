//go:build !windows

package procutil

import (
	"os/exec"
	"syscall"
	"time"
)

// Configure places cmd in its own process group so cancelling the context cleanly stops ffmpeg/yt-dlp and all child processes,
// and normalizes LC_NUMERIC=C so subprocess numeric output is immune to host locale differences.
func Configure(cmd *exec.Cmd) {
	applyCNumericLocale(cmd)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 10 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

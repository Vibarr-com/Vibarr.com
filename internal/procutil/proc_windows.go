//go:build windows

package procutil

import (
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// Configure starts cmd in a new process group and, on context cancel, kills the whole process
// tree (taskkill /T) so ffmpeg children spawned by yt-dlp are not left running as orphans.
func Configure(cmd *exec.Cmd) {
	applyCNumericLocale(cmd)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	cmd.WaitDelay = 10 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = kill.Run()
		// Fallback / belt-and-braces: always kill the direct child too.
		return cmd.Process.Kill()
	}
}

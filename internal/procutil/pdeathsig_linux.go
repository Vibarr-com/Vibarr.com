//go:build linux

package procutil

import (
	"os/exec"
	"runtime"
	"syscall"
)

// TieToParentLifetime makes the Linux kernel kill the child process if this process dies for any
// reason (including SIGKILL and OOM), preventing orphaned encoders or downloaders from writing to
// folders nobody owns. The death signal is bound to the starting OS thread, so the caller must
// defer the returned release function until after cmd.Wait().
func TieToParentLifetime(cmd *exec.Cmd) func() {
	runtime.LockOSThread()
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
	return runtime.UnlockOSThread
}

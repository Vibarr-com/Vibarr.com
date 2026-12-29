//go:build !linux

package procutil

import "os/exec"

// TieToParentLifetime is a no-op on platforms without Linux PR_SET_PDEATHSIG.
func TieToParentLifetime(_ *exec.Cmd) func() {
	return func() {}
}

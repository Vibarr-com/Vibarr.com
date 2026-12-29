//go:build windows

package player

import (
	"os/exec"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ntdll            = windows.NewLazySystemDLL("ntdll.dll")
	ntSuspendProcess = ntdll.NewProc("NtSuspendProcess")
	ntResumeProcess  = ntdll.NewProc("NtResumeProcess")

	pausedJobLimits = windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
)

// pausedJob ends its processes when Vibarr exits: a paused one would otherwise stay forever.
var pausedJob = sync.OnceValue(func() windows.Handle {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&pausedJobLimits)), uint32(unsafe.Sizeof(pausedJobLimits))); err != nil {
		_ = windows.CloseHandle(job)
		return 0
	}
	return job
})

// suspendProcessGroup pauses cmd and its children, or nothing when one of them cannot be paused.
func suspendProcessGroup(cmd *exec.Cmd) bool {
	paused := false
	withProcessTree(cmd, func(tree []windows.Handle, complete bool) {
		if !complete {
			return
		}
		for i, h := range tree {
			if !ntCall(ntSuspendProcess, h) {
				for _, earlier := range tree[:i] {
					ntCall(ntResumeProcess, earlier)
				}
				return
			}
			// Best effort: a process that already has a job of its own may refuse a second one.
			_ = windows.AssignProcessToJobObject(pausedJob(), h)
		}
		paused = true
	})
	return paused
}

func resumeProcessGroup(cmd *exec.Cmd) {
	withProcessTree(cmd, func(tree []windows.Handle, _ bool) {
		for _, h := range tree {
			ntCall(ntResumeProcess, h)
		}
	})
}

func ntCall(proc *windows.LazyProc, h windows.Handle) bool {
	status, _, _ := proc.Call(uintptr(h))
	return int32(status) >= 0
}

// withProcessTree calls f with open handles to cmd's process and everything it started, parents
// first. When Windows cannot list the processes, complete is false and tree holds only cmd's own, so
// a paused conversion can still be resumed. f is not called once cmd has been waited for, when its
// process id may belong to another program.
func withProcessTree(cmd *exec.Cmd, f func(tree []windows.Handle, complete bool)) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.WithHandle(func(root uintptr) {
		children, err := childProcessIDs()
		tree := []windows.Handle{windows.Handle(root)}
		pids := []uint32{uint32(cmd.Process.Pid)}
		for i := 0; i < len(tree); i++ {
			for _, pid := range children[pids[i]] {
				if h, ok := openChild(tree[i], pid); ok {
					tree = append(tree, h)
					pids = append(pids, pid)
				}
			}
		}
		defer func() {
			for _, h := range tree[1:] {
				_ = windows.CloseHandle(h)
			}
		}()
		f(tree, err == nil)
	})
}

func childProcessIDs() (map[uint32][]uint32, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)
	children := map[uint32][]uint32{}
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		children[entry.ParentProcessID] = append(children[entry.ParentProcessID], entry.ProcessID)
	}
	if err != windows.ERROR_NO_MORE_FILES {
		return nil, err
	}
	return children, nil
}

// openChild opens a running child of parent. Windows reuses process ids, so a process older than
// parent only looks like its child and is refused.
func openChild(parent windows.Handle, pid uint32) (windows.Handle, bool) {
	h, err := windows.OpenProcess(windows.PROCESS_SUSPEND_RESUME|windows.PROCESS_QUERY_LIMITED_INFORMATION|
		windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return 0, false
	}
	parentStart, parentOK := processStart(parent)
	childStart, childOK := processStart(h)
	state, err := windows.WaitForSingleObject(h, 0)
	running := err == nil && state == uint32(windows.WAIT_TIMEOUT)
	if !parentOK || !childOK || childStart < parentStart || !running {
		_ = windows.CloseHandle(h)
		return 0, false
	}
	return h, true
}

func processStart(h windows.Handle) (int64, bool) {
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return 0, false
	}
	return created.Nanoseconds(), true
}

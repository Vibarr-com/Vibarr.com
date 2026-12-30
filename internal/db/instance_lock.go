package db

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// instanceLockFilename is the lock file kept in the config folder while a server process runs.
const instanceLockFilename = "vibarr.lock"

// ErrConfigDirInUse is returned by LockConfigDir when another live process holds the lock.
var ErrConfigDirInUse = errors.New("config folder is already in use")

// ErrInstanceLockUnsupported is returned when the OS/filesystem cannot acquire an exclusive lock
// on the config folder and VIBARR_ALLOW_NO_INSTANCE_LOCK=1 is not set.
var ErrInstanceLockUnsupported = errors.New("config folder filesystem does not support exclusive file locking")

// ErrConfigDirNotWritable is returned when the user Vibarr runs as may not write to the config folder.
var ErrConfigDirNotWritable = errors.New("Vibarr is not allowed to write to the config folder")

const AllowNoInstanceLockEnv = "VIBARR_ALLOW_NO_INSTANCE_LOCK"

// lockStoppingMark is the second line of the lock file while its holder shuts down.
const lockStoppingMark = "stopping"

const lockRetryInterval = 100 * time.Millisecond

// ConfigDirInUseError says which process holds the config folder. It matches ErrConfigDirInUse.
type ConfigDirInUseError struct {
	Dir      string
	PID      int
	Stopping bool
}

func (e *ConfigDirInUseError) Holder() string {
	if e.PID > 0 {
		return fmt.Sprintf("another Vibarr process (PID %d)", e.PID)
	}
	return "another Vibarr process"
}

func (e *ConfigDirInUseError) Error() string {
	if e.Stopping {
		return fmt.Sprintf("%v: %s is still shutting down with %s; start this one again once it has stopped",
			ErrConfigDirInUse, e.Holder(), e.Dir)
	}
	return fmt.Sprintf("%v: %s is running with %s; stop it first or start this one with a different --config-dir",
		ErrConfigDirInUse, e.Holder(), e.Dir)
}

func (e *ConfigDirInUseError) Is(target error) bool { return target == ErrConfigDirInUse }

// ConfigDirLock is a held lock on the config folder.
type ConfigDirLock struct {
	f    *os.File
	once sync.Once
}

// MarkStopping notes in the lock file that the holder has begun to shut down, so a start that
// follows closely waits for the folder instead of giving up.
func (l *ConfigDirLock) MarkStopping() {
	if l == nil || l.f == nil {
		return
	}
	_, _ = l.f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"+lockStoppingMark+"\n"), 0)
}

// Release frees the folder for the next process. It is safe to call more than once.
func (l *ConfigDirLock) Release() {
	if l == nil || l.f == nil {
		return
	}
	l.once.Do(func() { _ = l.f.Close() })
}

// LockConfigDir takes an exclusive lock on the config folder so two server processes can never write
// the same databases at once. The operating system drops the lock when the process exits, however it
// exits, so a crash never leaves a stale lock behind. The returned release func is safe to call once.
func LockConfigDir(configDir string) (release func(), err error) {
	l, err := lockConfigDir(configDir)
	if err != nil {
		return nil, err
	}
	return l.Release, nil
}

// LockConfigDirWait is LockConfigDir for a server start that may closely follow a stop. While
// another process holds the folder it keeps trying: up to stoppingWait when the holder says it is
// shutting down, up to runningWait otherwise. waiting, when set, is told once who holds the folder.
func LockConfigDirWait(configDir string, runningWait, stoppingWait time.Duration, waiting func(holder string, stopping bool)) (*ConfigDirLock, error) {
	start := time.Now()
	told := false
	for {
		l, err := lockConfigDir(configDir)
		var inUse *ConfigDirInUseError
		if !errors.As(err, &inUse) {
			return l, err
		}
		limit := runningWait
		if inUse.Stopping {
			limit = stoppingWait
		}
		if time.Since(start) >= limit {
			return nil, err
		}
		if !told && waiting != nil {
			waiting(inUse.Holder(), inUse.Stopping)
			told = true
		}
		time.Sleep(lockRetryInterval)
	}
}

func lockConfigDir(configDir string) (*ConfigDirLock, error) {
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(configDir, instanceLockFilename)
	f, held, err := openExclusiveLockFile(path)
	if held {
		pid, stopping := readLockOwner(path)
		return nil, &ConfigDirInUseError{Dir: configDir, PID: pid, Stopping: stopping}
	}
	if err != nil && errors.Is(err, fs.ErrPermission) {
		who := ""
		if os.Getuid() >= 0 {
			who = fmt.Sprintf(" as user %d:%d", os.Getuid(), os.Getgid())
		}
		return nil, fmt.Errorf("%w (%s)%s: give that user write access to the folder, or in Docker start the container with PUID/PGID so Vibarr can fix the ownership itself",
			ErrConfigDirNotWritable, configDir, who)
	}
	if err != nil || f == nil {
		if allowUnsafeEnv(AllowNoInstanceLockEnv) {
			return &ConfigDirLock{}, nil
		}
		return nil, fmt.Errorf("%w (%s): %v (move --config-dir to a local disk or set %s=1 to override)",
			ErrInstanceLockUnsupported, configDir, err, AllowNoInstanceLockEnv)
	}
	if f.Truncate(0) == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	return &ConfigDirLock{f: f}, nil
}

// readLockOwner reads the holder's PID and whether it has said it is shutting down.
func readLockOwner(path string) (pid int, stopping bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	pid, err = strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil {
		return 0, false
	}
	return pid, len(lines) > 1 && strings.TrimSpace(lines[1]) == lockStoppingMark
}

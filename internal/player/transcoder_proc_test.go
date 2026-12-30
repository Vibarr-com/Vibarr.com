package player

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/procutil"
)

const (
	pauseHelperRole = "VIBARR_TEST_PAUSE_ROLE"
	pauseHelperFile = "VIBARR_TEST_PAUSE_FILE"
)

// TestPauseHelperProcess is not a test: it is the process the pause test starts. "launcher" only
// starts "writer" and waits for it, like a package manager's ffmpeg stub; "writer" keeps appending.
func TestPauseHelperProcess(t *testing.T) {
	switch os.Getenv(pauseHelperRole) {
	case "launcher":
		child := exec.Command(os.Args[0], "-test.run=^TestPauseHelperProcess$")
		child.Env = append(os.Environ(), pauseHelperRole+"=writer")
		_ = child.Run()
	case "writer":
		f, err := os.OpenFile(os.Getenv(pauseHelperFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if _, err := f.Write([]byte("x")); err != nil {
				return
			}
		}
	default:
		t.Skip("only runs as a helper process")
	}
}

func TestPausedConversionStopsWritingUntilResumed(t *testing.T) {
	for _, role := range []string{"writer", "launcher"} {
		t.Run(role, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out")
			ctx, cancel := context.WithCancel(context.Background())
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPauseHelperProcess$")
			procutil.Configure(cmd)
			cmd.Env = append(os.Environ(), pauseHelperRole+"="+role, pauseHelperFile+"="+out)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				cancel()
				_ = cmd.Wait()
			}()
			size := func() int64 {
				st, err := os.Stat(out)
				if err != nil {
					return 0
				}
				return st.Size()
			}
			waitGrowth := func(from int64) {
				t.Helper()
				for end := time.Now().Add(20 * time.Second); size() <= from; time.Sleep(10 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatalf("output stayed at %d bytes", from)
					}
				}
			}
			waitGrowth(0)

			if !suspendProcessGroup(cmd) {
				t.Fatal("the running conversion could not be paused")
			}
			time.Sleep(100 * time.Millisecond)
			paused := size()
			time.Sleep(300 * time.Millisecond)
			if got := size(); got != paused {
				t.Fatalf("output grew from %d to %d bytes while paused", paused, got)
			}

			resumeProcessGroup(cmd)
			waitGrowth(paused)
		})
	}
}

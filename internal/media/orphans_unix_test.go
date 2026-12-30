//go:build !windows

package media

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

const orphanStandInEnv = "VIBARR_TEST_ENCODER_STAND_IN"

func TestMain(m *testing.M) {
	if os.Getenv(orphanStandInEnv) == "1" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// startStandIn runs this test binary under the given executable name so it shows up in the process
// table like an encoder would, without running any real encoder.
func startStandIn(t *testing.T, dir, exeName string, args ...string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, exeName)
	if _, err := os.Lstat(link); err != nil {
		if err := os.Symlink(self, link); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(link, args...)
	cmd.Env = append(os.Environ(), orphanStandInEnv+"=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	return cmd
}

func alive(cmd *exec.Cmd) bool {
	return syscall.Kill(cmd.Process.Pid, 0) == nil
}

func TestKillOrphanedEncodersOnlyStopsEncodersWritingToItsTempFiles(t *testing.T) {
	dir := t.TempDir()
	mine := filepath.Join(dir, "lib", ".Movie (2020).vibarr.tmp.7.mkv")
	other := filepath.Join(dir, "lib", ".Movie (2020).vibarr.tmp.8.mkv")

	orphan := startStandIn(t, dir, "ffmpeg", "-hide_banner", "-i", "file:"+filepath.Join(dir, "lib", "Movie (2020).mkv"), "-y", "file:"+mine)
	unrelatedEncoder := startStandIn(t, dir, "ffmpeg", "-i", "file:"+mine, "-y", "file:"+other)
	notAnEncoder := startStandIn(t, dir, "backup-tool", "-y", "file:"+mine)
	time.Sleep(200 * time.Millisecond)

	if n := KillOrphanedEncoders(context.Background(), []string{mine}); n != 1 {
		t.Fatalf("expected exactly one orphan to be stopped, got %d", n)
	}
	// Reap so the kill is observable; a zombie still answers signal 0.
	_, _ = orphan.Process.Wait()
	if alive(orphan) {
		t.Fatal("the encoder writing to this install's temp file is still running")
	}
	if !alive(unrelatedEncoder) {
		t.Fatal("an encoder writing somewhere else was killed")
	}
	if !alive(notAnEncoder) {
		t.Fatal("a process that is not an encoder was killed")
	}
}

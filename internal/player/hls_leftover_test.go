//go:build !windows

package player

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestLeftoverHelperServer is the server that gets killed in the test below.
func TestLeftoverHelperServer(t *testing.T) {
	base := os.Getenv("VIBARR_TEST_LEFTOVER_BASE")
	if base == "" {
		t.Skip("helper process only")
	}
	m := NewLiveTranscodeManager(LiveManagerConfig{BaseDir: base, FFmpegPath: os.Getenv("VIBARR_TEST_LEFTOVER_BIN")})
	info, err := m.StartHLS(context.Background(), startReq(t, 1, "a.mkv", "h264"))
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("SESSION", info.ID)
	time.Sleep(time.Minute)
}

func TestRestartRemovesFoldersOfKilledServer(t *testing.T) {
	base, tools := t.TempDir(), t.TempDir()
	bin, pidFile := filepath.Join(tools, "ffmpeg"), filepath.Join(tools, "pid")
	script := `#!/bin/sh
for a; do last="$a"; done
dir=$(dirname "$last")
echo $$ > "` + pidFile + `"
printf 'segment' > "$dir/seg_00000.ts"
printf '#EXTM3U\n#EXTINF:4.0,\nseg_00000.ts\n' > "$dir/index.m3u8"
n=0
while [ $n -lt 300 ] && printf 'x' 2>/dev/null > "$dir/part_$n"; do n=$((n+1)); sleep 0.1; done
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	server := exec.Command(os.Args[0], "-test.run=^TestLeftoverHelperServer$")
	server.Env = append(os.Environ(), "VIBARR_TEST_LEFTOVER_BASE="+base, "VIBARR_TEST_LEFTOVER_BIN="+bin)
	out, err := server.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Process.Kill() }()
	dir := ""
	for sc := bufio.NewScanner(out); dir == "" && sc.Scan(); {
		if id, ok := strings.CutPrefix(sc.Text(), "SESSION "); ok {
			dir = filepath.Join(base, "vibarr-hls-"+id)
		}
	}
	if dir == "" {
		t.Fatal("the helper server started no session")
	}
	raw, _ := os.ReadFile(pidFile)
	encoder, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(-encoder, syscall.SIGKILL) }()

	// A second server that shares the temp folder leaves a running server's session alone.
	other := NewLiveTranscodeManager(LiveManagerConfig{BaseDir: base})
	other.Shutdown()
	if _, err := os.Stat(filepath.Join(dir, "index.m3u8")); err != nil {
		t.Fatalf("the folder of a running server was removed: %v", err)
	}

	_ = server.Process.Kill()
	_ = server.Wait()
	m := NewLiveTranscodeManager(LiveManagerConfig{BaseDir: base})
	t.Cleanup(m.Shutdown)
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, statErr := os.Stat(dir)
		alive := syscall.Kill(encoder, 0) == nil
		if os.IsNotExist(statErr) && !alive {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after the restart: folder removed %v, old encoder still running %v", os.IsNotExist(statErr), alive)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

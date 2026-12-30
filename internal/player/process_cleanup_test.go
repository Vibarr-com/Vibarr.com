//go:build !windows

package player

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// pidFFmpeg imitates ffmpeg, records its process id in the returned file, waits startDelay
// before producing output and then keeps running like a long transcode.
func pidFFmpeg(t *testing.T, startDelay string) (bin, pidFile string) {
	t.Helper()
	dir := t.TempDir()
	pidFile = filepath.Join(dir, "pids")
	script := `#!/bin/sh
echo $$ >> '` + pidFile + `'
for a; do last="$a"; done
sleep ` + startDelay + `
if [ "$last" = "pipe:1" ]; then
  while :; do printf 'ftypisom-fake-fragment' || exit 0; sleep 0.05; done
fi
dir=$(dirname "$last")
printf 'segment' > "$dir/seg_00000.ts"
printf '#EXTM3U\n#EXT-X-VERSION:3\n#EXTINF:4.000000,\nseg_00000.ts\n' > "$dir/index.m3u8"
exec sleep 30
`
	bin = filepath.Join(dir, "ffmpeg")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, pidFile
}

func livePIDs(t *testing.T, pidFile string) []int {
	t.Helper()
	raw, _ := os.ReadFile(pidFile)
	var alive []int
	for _, f := range strings.Fields(string(raw)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			t.Fatalf("bad pid %q", f)
		}
		if syscall.Kill(pid, 0) == nil {
			alive = append(alive, pid)
		}
	}
	return alive
}

func waitLivePIDs(t *testing.T, pidFile string, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		alive := livePIDs(t, pidFile)
		if len(alive) == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("want %d ffmpeg processes running, got %v", want, alive)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func sessionFolders(t *testing.T, base string) int {
	t.Helper()
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func TestRapidSeeksLeaveOneFFmpegAndOneFolder(t *testing.T) {
	bin, pidFile := pidFFmpeg(t, "0.05")
	m, base := newTestManager(t, bin)
	req := startReq(t, 1, "a.mkv", "h264")
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := req
			r.StartS = float64(i * 60)
			_, _ = m.StartHLS(context.Background(), r)
		}(i)
	}
	wg.Wait()
	sessions := len(m.ListActiveSessions())
	if sessions > 1 {
		t.Fatalf("want at most one session after seeking, got %d", sessions)
	}
	waitLivePIDs(t, pidFile, sessions)
	if n := sessionFolders(t, base); n != sessions {
		t.Fatalf("want %d session folders, got %d", sessions, n)
	}
}

func TestTabClosedWhileStartingKillsFFmpeg(t *testing.T) {
	bin, pidFile := pidFFmpeg(t, "20")
	m, base := newTestManager(t, bin)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := m.StartHLS(ctx, startReq(t, 1, "a.mkv", "h264"))
		done <- err
	}()
	waitLivePIDs(t, pidFile, 1)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("want an error for the abandoned start")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("start did not return after the client went away")
	}
	waitLivePIDs(t, pidFile, 0)
	if n := sessionFolders(t, base); n != 0 || len(m.ListActiveSessions()) != 0 {
		t.Fatalf("abandoned start left %d folders and %d sessions", n, len(m.ListActiveSessions()))
	}
}

func TestFMP4SeekAndDisconnectKillFFmpeg(t *testing.T) {
	bin, pidFile := pidFFmpeg(t, "0")
	m, _ := newTestManager(t, bin)
	req := startReq(t, 1, "a.mkv", "h264")
	first := make(chan error, 1)
	go func() { first <- m.StreamFMP4(context.Background(), io.Discard, req) }()
	waitLivePIDs(t, pidFile, 1)

	ctx, cancel := context.WithCancel(context.Background())
	seek := req
	seek.StartS = 600
	second := make(chan error, 1)
	go func() { second <- m.StreamFMP4(ctx, io.Discard, seek) }()
	select {
	case <-first:
	case <-time.After(5 * time.Second):
		t.Fatal("the earlier stream kept running after a seek")
	}
	waitLivePIDs(t, pidFile, 1)
	if n := len(m.ListActiveSessions()); n != 1 {
		t.Fatalf("want one session after the seek, got %d", n)
	}

	cancel()
	select {
	case <-second:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream kept running after the client went away")
	}
	waitLivePIDs(t, pidFile, 0)
	if n := len(m.ListActiveSessions()); n != 0 {
		t.Fatalf("want no sessions, got %d", n)
	}
}

// A transcode that has ended, cleanly or not, must not keep its worker slot while the viewer
// is still watching what was already produced.
func TestEndedTranscodeFreesItsWorkerSlot(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "ffmpeg")
	script := `#!/bin/sh
for a; do last="$a"; done
dir=$(dirname "$last")
printf 'segment' > "$dir/seg_00000.ts"
printf '#EXTM3U\n#EXT-X-VERSION:3\n#EXTINF:4.000000,\nseg_00000.ts\n#EXT-X-ENDLIST\n' > "$dir/index.m3u8"
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	m, _ := newTestManager(t, bin)
	info, err := m.StartHLS(context.Background(), startReq(t, 1, "a.mkv", "vc1"))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for m.Balancer().Snapshot().TotalActive != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the finished transcode still holds its worker slot")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := m.ServeHLSPlaylist(info.ID, 1); err != nil {
		t.Fatalf("the finished session must stay playable: %v", err)
	}
	if err := m.StopSession(info.ID, 1); err != nil {
		t.Fatal(err)
	}
	if n := m.Balancer().Snapshot().TotalActive; n != 0 {
		t.Fatalf("worker slots after stop: %d", n)
	}
}

// A viewer whose network dropped stops asking for segments: ffmpeg is paused once it is far
// enough ahead, and the idle sweep must still end the paused process and remove its folder.
func TestIdleSweepKillsPausedFFmpegAfterDroppedNetwork(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pids")
	script := `#!/bin/sh
echo $$ >> '` + pidFile + `'
for a; do last="$a"; done
dir=$(dirname "$last")
printf 'segment' > "$dir/seg_00000.ts"
{ printf '#EXTM3U\n'; i=0; while [ $i -lt 40 ]; do printf '#EXTINF:4.000000,\nseg_00000.ts\n'; i=$((i+1)); done; } > "$dir/index.m3u8"
exec sleep 30
`
	bin := filepath.Join(dir, "ffmpeg")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	m, base := newTestManager(t, bin)
	if _, err := m.StartHLS(context.Background(), startReq(t, 1, "a.mkv", "h264")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		list := m.ListActiveSessions()
		if len(list) == 1 && list[0].Throttled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("ffmpeg was not paused while far ahead of the viewer")
		}
		time.Sleep(50 * time.Millisecond)
	}
	m.cfg.IdleTimeout = time.Millisecond
	time.Sleep(10 * time.Millisecond)
	if n := m.ReapIdle(); n != 1 {
		t.Fatalf("want one idle session ended, got %d", n)
	}
	waitLivePIDs(t, pidFile, 0)
	if n := sessionFolders(t, base); n != 0 {
		t.Fatalf("session folders left behind: %d", n)
	}
}

// A player that keeps asking for the playlist of a transcode that crashed gets an error each
// time; those requests must not keep the dead session and its folder alive.
func TestPollingACrashedSessionDoesNotKeepItAlive(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "ffmpeg")
	script := `#!/bin/sh
for a; do last="$a"; done
dir=$(dirname "$last")
printf 'segment' > "$dir/seg_00000.ts"
printf '#EXTM3U\n#EXT-X-VERSION:3\n#EXTINF:4.000000,\nseg_00000.ts\n' > "$dir/index.m3u8"
exit 1
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	m, base := newTestManager(t, bin)
	info, err := m.StartHLS(context.Background(), startReq(t, 1, "a.mkv", "h264"))
	if err != nil {
		t.Fatal(err)
	}
	crashed := time.Now().Add(5 * time.Second)
	for {
		if _, err := m.ServeHLSPlaylist(info.ID, 1); err != nil {
			break
		}
		if time.Now().After(crashed) {
			t.Fatal("the crash was not noticed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.cfg.IdleTimeout = 200 * time.Millisecond
	until := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(until) {
		if _, err := m.ServeHLSPlaylist(info.ID, 1); err == nil {
			t.Fatal("want an error for the crashed transcode")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := m.ReapIdle(); n != 1 {
		t.Fatalf("want the crashed session ended, got %d", n)
	}
	if n := sessionFolders(t, base); n != 0 {
		t.Fatalf("session folders left behind: %d", n)
	}
}

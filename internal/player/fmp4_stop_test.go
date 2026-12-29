package player

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

// stuckWriter is a client that opened the stream and stopped reading.
type stuckWriter struct {
	once    sync.Once
	blocked chan struct{}
	free    chan struct{}
}

func (w *stuckWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.blocked) })
	<-w.free
	return len(p), nil
}

func TestStopFreesFMP4SessionWhoseClientStoppedReading(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in needs a POSIX shell")
	}
	bin := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf 'ftypisom'\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	m, _ := newTestManager(t, bin)
	w := &stuckWriter{blocked: make(chan struct{}), free: make(chan struct{})}
	streamed := make(chan struct{})
	go func() {
		defer close(streamed)
		_ = m.StreamFMP4(context.Background(), w, startReq(t, 1, "a.mkv", "vc1"))
	}()
	defer func() {
		close(w.free)
		<-streamed
	}()
	select {
	case <-w.blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not start")
	}
	list := m.ListActiveSessions()
	if len(list) != 1 || m.Balancer().Snapshot().TotalActive != 1 {
		t.Fatalf("want one running transcode, got %+v", list)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- m.StopSession(list[0].ID, 1) }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("stop is still waiting for a client that does not read")
	}
	if n := m.Balancer().Snapshot().TotalActive; n != 0 {
		t.Fatalf("encoder slot still counted as busy: %d", n)
	}
	if n := len(m.ListActiveSessions()); n != 0 {
		t.Fatalf("stopped session still listed: %d", n)
	}
}

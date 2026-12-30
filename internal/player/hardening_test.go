package player

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/media"
)

func TestSafeResolveBlocksNonExistentFileUnderEscapingSymlinkDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink test")
	}
	base := t.TempDir()
	root := filepath.Join(base, "library")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(root, "RealMovies"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	// Escaping symlink directory pointing outside media root.
	if err := os.Symlink(outside, filepath.Join(root, "EscapedDir")); err != nil {
		t.Fatal(err)
	}
	// Dangling symlink pointing to a non-existent file outside media root.
	if err := os.Symlink(filepath.Join(outside, "ghost.mkv"), filepath.Join(root, "dangling.mkv")); err != nil {
		t.Fatal(err)
	}
	// Contained internal symlink directory pointing inside media root.
	if err := os.Symlink(filepath.Join(root, "RealMovies"), filepath.Join(root, "InsideLink")); err != nil {
		t.Fatal(err)
	}

	if _, err := SafeResolve(root, "EscapedDir/NewShow/ep01.mkv"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("expected ErrUnsafePath for non-existent file under escaping symlink dir, got %v", err)
	}
	if _, err := SafeResolve(root, "dangling.mkv"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("expected ErrUnsafePath for dangling symlink, got %v", err)
	}

	resolved, err := SafeResolve(root, "InsideLink/Sub/new.mkv")
	if err != nil {
		t.Fatalf("expected contained symlink dir to resolve cleanly, got %v", err)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(realRoot, "RealMovies", "Sub", "new.mkv")
	if resolved != want {
		t.Fatalf("resolved path = %q, want %q", resolved, want)
	}
}

func TestIsLoopbackStreamURLRejectsUserinfoBypass(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"http://127.0.0.1:41234/s/abc123", true},
		{"http://127.0.0.1:1@evil.example/s/abc123", false},
		{"http://127.0.0.1:99999/s/abc123", false},
		{"http://127.0.0.1:0/s/abc123", false},
		{"http://127.0.0.1:8080/other/abc123", false},
		{"https://127.0.0.1:8080/s/abc123", false},
		{"http://127.0.0.1:8080/s/abc\r\n", false},
		{"http://[::1]:8080/s/abc123", false},
	}
	for _, tc := range cases {
		if got := isLoopbackStreamURL(tc.raw); got != tc.want {
			t.Errorf("isLoopbackStreamURL(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestLookupReservedNoDataRace(t *testing.T) {
	m := NewLiveTranscodeManager(LiveManagerConfig{
		BaseDir:      t.TempDir(),
		IdleTimeout:  time.Hour,
		ReapInterval: time.Hour,
		Inventory:    func(context.Context) []media.GPUDevice { return nil },
		ToneMap:      func(context.Context) bool { return false },
	})
	t.Cleanup(m.Shutdown)

	s, err := m.reserve("hls", LiveStartRequest{UserID: 7, Username: "alice", RelPath: "movie.mkv"})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				_, _ = m.lookup(s.info.ID, 7)
			}
		}()
	}

	if _, ok := m.markReady(s, false); !ok {
		t.Fatal("markReady returned false")
	}
	wg.Wait()

	got, err := m.lookup(s.info.ID, 7)
	if err != nil || got != s {
		t.Fatalf("lookup after markReady = (%v, %v), want session", got, err)
	}
}

func TestStreamFMP4RefreshesLastTouchWhileStreaming(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake ffmpeg script test")
	}
	dir := t.TempDir()
	fakeFFmpeg := filepath.Join(dir, "fake-ffmpeg")
	script := "#!/bin/sh\nprintf 'chunk1'\nsleep 2.2\nprintf 'chunk2'\n"
	if err := os.WriteFile(fakeFFmpeg, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	inFile := filepath.Join(dir, "sample.mkv")
	if err := os.WriteFile(inFile, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}

	m := NewLiveTranscodeManager(LiveManagerConfig{
		BaseDir:      dir,
		FFmpegPath:   fakeFFmpeg,
		IdleTimeout:  time.Hour,
		ReapInterval: time.Hour,
		Inventory:    func(context.Context) []media.GPUDevice { return nil },
		ToneMap:      func(context.Context) bool { return false },
	})
	t.Cleanup(m.Shutdown)

	var touches atomic.Int32
	pol := media.DefaultLiveTranscodePolicy()
	pol.HWMode = media.LiveHWCPUOnly
	ir := src("matroska,webm", "h264", 1920, 1080, 8, "dts")
	dec := DecidePlayback(ir, ClientCapsFromUserAgent(chromeUA), pol)
	dec.Mode = ModeDirectStream
	dec.Delivery = DeliveryFMP4

	var out bytes.Buffer
	err := m.StreamFMP4(context.Background(), &out, LiveStartRequest{
		UserID:   1,
		Username: "tester",
		AbsPath:  inFile,
		RelPath:  "sample.mkv",
		Source:   ir,
		Decision: dec,
		Policy:   pol,
		OnTouch: func() {
			touches.Add(1)
		},
	})
	if err != nil {
		t.Fatalf("StreamFMP4: %v", err)
	}
	if got := out.String(); got != "chunk1chunk2" {
		t.Fatalf("stream output = %q, want %q", got, "chunk1chunk2")
	}
	if touches.Load() < 1 {
		t.Fatalf("expected active fMP4 stream to invoke OnTouch while streaming, got %d", touches.Load())
	}
}

func TestServeHLSSegmentMissingDoesNotAdvanceReqSeg(t *testing.T) {
	dir := t.TempDir()
	m := NewLiveTranscodeManager(LiveManagerConfig{
		BaseDir:      dir,
		IdleTimeout:  time.Hour,
		ReapInterval: time.Hour,
		Inventory:    func(context.Context) []media.GPUDevice { return nil },
		ToneMap:      func(context.Context) bool { return false },
	})
	t.Cleanup(m.Shutdown)

	s, err := m.reserve("hls", LiveStartRequest{UserID: 42, Username: "member", RelPath: "movie.mkv"})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	sessDir := filepath.Join(dir, s.info.ID)
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessDir, "seg_00000.m4s"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.dir = sessDir
	s.mu.Unlock()
	if _, ok := m.markReady(s, false); !ok {
		t.Fatal("markReady returned false")
	}

	// Requesting a non-existent far-future segment must return ErrSessionNotFound without bumping reqSeg.
	if _, _, err := m.ServeHLSSegment(s.info.ID, 42, "seg_99999.m4s"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("missing seg_99999 = %v, want ErrSessionNotFound", err)
	}
	if gotReq := s.reqSeg.Load(); gotReq > 0 {
		t.Fatalf("missing segment advanced reqSeg to %d, want <= 0", gotReq)
	}

	// Existing segment still succeeds and updates reqSeg.
	f, _, err := m.ServeHLSSegment(s.info.ID, 42, "seg_00000.m4s")
	if err != nil {
		t.Fatalf("existing seg_00000 = %v", err)
	}
	_ = f.Close()
}

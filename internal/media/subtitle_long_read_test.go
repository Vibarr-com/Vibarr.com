package media

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scriptedFFmpeg puts a shell script first in PATH under the name ffmpeg.
func scriptedFFmpeg(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ffmpeg"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func subtitledSample(t *testing.T) (string, int) {
	t.Helper()
	mkv := buildSubtitledMKV(t, t.TempDir())
	tracks, err := ListEmbeddedTextSubtitles(context.Background(), mkv, "sample.mkv")
	if err != nil || len(tracks) != 1 {
		t.Fatalf("tracks = %+v, err = %v", tracks, err)
	}
	return mkv, tracks[0].Index
}

func TestSubtitleReadThatRunsOutOfTimeKeepsTheLinesItHas(t *testing.T) {
	mkv, idx := subtitledSample(t)
	old := subtitleTimeout
	subtitleTimeout = func(int64) time.Duration { return 5 * time.Second }
	defer func() { subtitleTimeout = old }()
	scriptedFFmpeg(t, `printf 'WEBVTT\n\n00:01.000 --> 00:02.000\nFirst\n\n00:03.000 --> 00:04.000\nSecond\n\n00:05.000 --> 00:0'
exec sleep 60
`)
	vtt, err := ExtractEmbeddedSubtitleVTT(context.Background(), mkv, "sample.mkv", idx, 0)
	if err != nil {
		t.Fatalf("lines already read were thrown away: %v", err)
	}
	if got := string(vtt); !strings.Contains(got, "First") || !strings.Contains(got, "Second") || strings.Count(got, "-->") != 2 {
		t.Fatalf("vtt = %q", got)
	}
}

func TestSubtitleReadGoesOnAfterTheViewerLeaves(t *testing.T) {
	mkv, idx := subtitledSample(t)
	dir := t.TempDir()
	started, finish := filepath.Join(dir, "started"), filepath.Join(dir, "finish")
	scriptedFFmpeg(t, `echo run >> '`+started+`'
while [ ! -e '`+finish+`' ]; do sleep 0.1; done
printf 'WEBVTT\n\n00:01.000 --> 00:02.000\nPatience\n\n'
`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := make(chan error, 1)
	go func() {
		_, err := ExtractEmbeddedSubtitleVTT(ctx, mkv, "sample.mkv", idx, 0)
		first <- err
	}()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("ffmpeg was not started")
		}
	}
	cancel()
	if err := <-first; err == nil {
		t.Fatal("cancelled request returned a track")
	}
	if err := os.WriteFile(finish, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	vtt, err := ExtractEmbeddedSubtitleVTT(context.Background(), mkv, "sample.mkv", idx, 0)
	if err != nil || !strings.Contains(string(vtt), "Patience") {
		t.Fatalf("vtt = %q, err = %v", vtt, err)
	}
	runs, err := os.ReadFile(started)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(runs), "run"); n != 1 {
		t.Fatalf("the video was read %d times, want 1", n)
	}
}

func TestAbandonedSubtitleReadsAreLimited(t *testing.T) {
	s := &subtitleRuns{runs: map[subtitleKey]*subtitleRun{}}
	release := make(chan struct{})
	const n = maxAbandonedSubtitleRuns + 1
	ended := make(chan error, n)
	for i := 0; i < n; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := s.do(ctx, subtitleKey{stream: i}, time.Minute, func(runCtx context.Context) (string, error) {
			select {
			case <-runCtx.Done():
			case <-release:
			}
			ended <- runCtx.Err()
			return "", runCtx.Err()
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	}
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("the read over the limit ended with %v, want cancelled", err)
	}
	if len(ended) != 0 {
		t.Fatal("a read within the limit was stopped")
	}
	close(release)
	for i := 1; i < n; i++ {
		if err := <-ended; err != nil {
			t.Fatalf("a read within the limit was stopped: %v", err)
		}
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		s.mu.Lock()
		left, abandoned := len(s.runs), s.abandoned
		s.mu.Unlock()
		if left == 0 && abandoned == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d reads and %d abandoned still counted", left, abandoned)
		}
	}
}

func TestSubtitleTimeoutGrowsWithTheFile(t *testing.T) {
	for size, want := range map[int64]time.Duration{1 << 20: 2 * time.Minute, 25 << 30: 1024 * time.Second, 1 << 40: time.Hour} {
		if got := subtitleTimeout(size); got != want {
			t.Errorf("subtitleTimeout(%d) = %v, want %v", size, got, want)
		}
	}
}

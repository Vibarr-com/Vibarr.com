package media

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func buildSubtitledMKV(t *testing.T, dir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script stand-in for ffmpeg")
	}
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not available", bin)
		}
	}
	srtPath := filepath.Join(dir, "sample.srt")
	mkvPath := filepath.Join(dir, "sample.mkv")
	if err := os.WriteFile(srtPath, []byte("1\n00:00:01,000 --> 00:00:03,000\nCached Line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "color=c=black:s=160x90:d=2:r=10",
		"-i", srtPath,
		"-c:v", "libx264", "-preset", "ultrafast", "-c:s", "srt",
		mkvPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("could not build sample mkv: %v (%s)", err, out)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(mkvPath, old, old); err != nil {
		t.Fatal(err)
	}
	return mkvPath
}

// brokenFFmpeg puts a failing ffmpeg first in PATH while keeping the real ffprobe reachable.
func brokenFFmpeg(t *testing.T) {
	t.Helper()
	probe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not available")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ffmpeg"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+filepath.Dir(probe))
}

func TestEmbeddedSubtitleIsExtractedOncePerFileVersion(t *testing.T) {
	mkv := buildSubtitledMKV(t, t.TempDir())
	ctx := context.Background()
	tracks, err := ListEmbeddedTextSubtitles(ctx, mkv, "sample.mkv")
	if err != nil || len(tracks) != 1 {
		t.Fatalf("tracks = %+v, err = %v", tracks, err)
	}
	idx := tracks[0].Index
	first, err := ExtractEmbeddedSubtitleVTT(ctx, mkv, "sample.mkv", idx, 0)
	if err != nil {
		t.Fatalf("first extract: %v", err)
	}
	if !strings.Contains(string(first), "00:00:01.000") {
		t.Fatalf("unexpected first VTT: %q", first)
	}

	brokenFFmpeg(t)

	again, err := ExtractEmbeddedSubtitleVTT(ctx, mkv, "sample.mkv", idx, 0)
	if err != nil {
		t.Fatalf("repeat request ran ffmpeg again: %v", err)
	}
	if string(again) != string(first) {
		t.Fatalf("repeat request differs: %q vs %q", again, first)
	}
	shifted, err := ExtractEmbeddedSubtitleVTT(ctx, mkv, "sample.mkv", idx, 1500)
	if err != nil {
		t.Fatalf("sync offset change ran ffmpeg again: %v", err)
	}
	if !strings.Contains(string(shifted), "00:00:02.500") || !strings.Contains(string(shifted), "Cached Line") {
		t.Fatalf("offset not applied to remembered track: %q", shifted)
	}

	// A rewritten file must not be answered from the old version.
	newer := time.Now().Add(-30 * time.Minute)
	if err := os.Chtimes(mkv, newer, newer); err != nil {
		t.Fatal(err)
	}
	if _, err := ExtractEmbeddedSubtitleVTT(ctx, mkv, "sample.mkv", idx, 0); err == nil {
		t.Fatal("changed file was served from the remembered copy")
	}
}

func TestSubtitleCacheStaysBounded(t *testing.T) {
	c := &subtitleCache{entries: map[subtitleKey]subtitleEntry{}}
	big := strings.Repeat("x", subtitleCacheMaxBytes/4)
	for i := 0; i < subtitleCacheEntries*3; i++ {
		c.put(subtitleKey{path: "a", stream: i}, big)
	}
	if len(c.entries) > subtitleCacheEntries || c.bytes > subtitleCacheMaxBytes {
		t.Fatalf("cache grew to %d entries, %d bytes", len(c.entries), c.bytes)
	}
	if len(c.order) != len(c.entries) {
		t.Fatalf("order list has %d keys for %d entries", len(c.order), len(c.entries))
	}
	last := subtitleKey{path: "a", stream: subtitleCacheEntries*3 - 1}
	if _, ok := c.get(last); !ok {
		t.Fatal("newest entry was evicted")
	}
}

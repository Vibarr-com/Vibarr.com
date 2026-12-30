package creators_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/creators"
)

// writeFloodingDownloader installs a stub that prints far more than the capture limit and then exits
// with exitCode, creating marker next to itself just before it exits.
func writeFloodingDownloader(t *testing.T, exitCode string) (bin, marker string) {
	t.Helper()
	dir := t.TempDir()
	bin = filepath.Join(dir, "yt-dlp-flood")
	marker = filepath.Join(dir, "finished")
	script := "#!/bin/sh\n" +
		"dd if=/dev/zero bs=1048576 count=40 2>/dev/null\n" +
		"touch '" + marker + "'\n" +
		"exit " + exitCode + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	return bin, marker
}

func TestRunSyncDoesNotStallWhenDownloaderFloodsStdout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub test is unix-only")
	}
	mediaDir := t.TempDir()
	jail, err := creators.EnsureJailDir(mediaDir, "floodch")
	if err != nil {
		t.Fatalf("EnsureJailDir: %v", err)
	}
	bin, marker := writeFloodingDownloader(t, "0")
	ch := creators.Channel{ChannelURL: "https://www.youtube.com/@floodch/videos", Quality: "1080p", MaxVideos: 5}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _, err = creators.RunSync(ctx, bin, ch, jail)
	if err == nil {
		t.Fatal("expected oversized downloader output to be rejected")
	}
	if !strings.Contains(err.Error(), "more output than") {
		t.Fatalf("expected a clear oversized-output error, got: %v", err)
	}
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("downloader was blocked on a full pipe and had to be killed instead of finishing: %v", err)
	}
}

func TestRunArchiveDoesNotStallWhenDownloaderFloodsStdout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub test is unix-only")
	}
	mediaDir := t.TempDir()
	jail, err := creators.EnsureJailDir(mediaDir, "floodch")
	if err != nil {
		t.Fatalf("EnsureJailDir: %v", err)
	}
	bin, marker := writeFloodingDownloader(t, "101")
	ch := creators.Channel{ChannelURL: "https://www.youtube.com/@floodch/videos", Quality: "1080p", MaxVideos: 5}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, _, err := creators.RunArchive(ctx, bin, ch, mediaDir, jail); err != nil {
		t.Fatalf("RunArchive: %v", err)
	}
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatal("downloader was blocked on a full pipe and had to be killed instead of finishing")
	}
}

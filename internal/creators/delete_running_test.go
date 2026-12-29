package creators

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestDeleteWithFilesStopsRunningArchiveAndLeavesNoFolderBehind(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub test is unix-only")
	}
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	mediaDir := t.TempDir()
	binDir := t.TempDir()
	started := filepath.Join(binDir, "started")
	// Stub downloader: signals that it is running, then writes a video into its home folder later.
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do case \"$a\" in home:*) home=\"${a#home:}\";; esac; done\n" +
		"touch '" + started + "'\n" +
		"sleep 2\n" +
		"mkdir -p \"$home\"\n" +
		"echo late > \"$home/2026-12-01 - Late [AAAAAAAAAAA].mkv\"\n"
	bin := filepath.Join(binDir, "yt-dlp-slow")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	svc := NewService(dbm)
	ch, err := svc.Create(ctx, CreateInput{Title: "Doomed", ChannelURL: "https://www.youtube.com/@doomedchannel", MaxVideos: 3})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	jail, err := JailDir(mediaDir, ch.FolderSlug)
	if err != nil {
		t.Fatalf("JailDir: %v", err)
	}

	archiveDone := make(chan struct{})
	go func() {
		defer close(archiveDone)
		_, _ = svc.ArchiveChannel(ctx, ch.ID, mediaDir, bin)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stub downloader never started")
		}
		time.Sleep(20 * time.Millisecond)
	}

	if err := svc.Delete(ctx, ch.ID, true, mediaDir); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	select {
	case <-archiveDone:
	case <-time.After(30 * time.Second):
		t.Fatal("archive run did not stop after its channel was deleted")
	}
	// Give a downloader that was left running time to write its late file.
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(jail); !os.IsNotExist(err) {
		entries, _ := os.ReadDir(jail)
		t.Fatalf("channel folder exists after delete-with-files (%d entries): the downloader kept running", len(entries))
	}
}

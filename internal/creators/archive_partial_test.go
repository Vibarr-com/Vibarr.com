package creators

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestArchiveRecordsCompletedVideosWhenLaterVideoFails(t *testing.T) {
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

	// Stub downloader: writes a non-video sidecar line (no [id]) AND a real video, then exits 1
	// simulating a channel with one members-only or region-blocked video after a completed download.
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do case \"$a\" in home:*) home=\"${a#home:}\";; esac; done\n" +
		"mkdir -p \"$home\"\n" +
		"echo note > \"$home/readme.txt\"\n" +
		"echo vid1 > \"$home/2026-12-01 - First Video [dQw4w9WgXcQ].mkv\"\n" +
		"echo \"$home/readme.txt\"\n" +
		"echo \"$home/2026-12-01 - First Video [dQw4w9WgXcQ].mkv\"\n" +
		"echo 'ERROR: Video unavailable (members-only)' >&2\n" +
		"exit 1\n"
	bin := filepath.Join(binDir, "yt-dlp-partial")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	svc := NewService(dbm)
	ch, err := svc.Create(ctx, CreateInput{Title: "PartialChannel", ChannelURL: "https://www.youtube.com/@partialchannel", MaxVideos: 5})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	res, runErr := svc.ArchiveChannel(ctx, ch.ID, mediaDir, bin)
	if runErr != nil {
		t.Fatalf("one unavailable video must not fail the whole run: %v", runErr)
	}
	if len(res.ArchivedRelPaths) != 2 || len(res.VideoIDs) != 2 {
		t.Fatalf("expected aligned 2 paths and 2 video IDs, got paths=%v ids=%v", res.ArchivedRelPaths, res.VideoIDs)
	}
	if res.VideoIDs[0] != "" || res.VideoIDs[1] != "dQw4w9WgXcQ" {
		t.Fatalf("expected VideoIDs aligned with ArchivedRelPaths, got %v", res.VideoIDs)
	}

	got, err := svc.Get(ctx, ch.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.SyncState != "idle" || got.LastArchivedAt == "" || !strings.Contains(got.LastError, "members-only") {
		t.Fatalf("expected a finished run that keeps the reason as a warning, got state=%q err=%q", got.SyncState, got.LastError)
	}
	if got.ArchivedCount != 1 {
		t.Fatalf("expected archived_count=1 preserved on partial failure, got %d", got.ArchivedCount)
	}
	if len(got.Items) != 1 || got.Items[0].VideoID != "dQw4w9WgXcQ" || got.Items[0].Status != "archived" {
		t.Fatalf("expected completed video recorded in channel_items, got %+v", got.Items)
	}
	if filepath.Base(got.Items[0].FilePath) != "2026-12-01 - First Video [dQw4w9WgXcQ].mkv" {
		t.Fatalf("expected video mapped to its own file path, got %q", got.Items[0].FilePath)
	}
}

func TestArchiveStillFailsWhenNothingWasDownloaded(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bin := writeStubDownloader(t, "echo 'ERROR: network is unreachable' >&2\nexit 1\n")
	ch, err := svc.Create(ctx, CreateInput{ChannelURL: "@offlinechannel"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ArchiveChannel(ctx, ch.ID, t.TempDir(), bin); err == nil {
		t.Fatal("expected an error when no video was downloaded")
	}
	if got, _ := svc.Get(ctx, ch.ID); got.SyncState != "error" {
		t.Fatalf("sync_state = %q, want error", got.SyncState)
	}
}

func TestResolveBinaryRejectsSymlinkIntoMediaDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test is unix-only")
	}
	mediaDir := t.TempDir()
	outsideDir := t.TempDir()
	payload := filepath.Join(mediaDir, "evil-yt-dlp")
	if err := os.WriteFile(payload, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(outsideDir, "yt-dlp-link")
	if err := os.Symlink(payload, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveBinary(linkPath, mediaDir); err == nil {
		t.Fatalf("expected ResolveBinary to reject symlink resolving inside media_dir")
	}
}

func TestConcurrentChannelUpdatesPreserveBothFields(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm)
	ch, err := svc.Create(ctx, CreateInput{Title: "PatchRace", ChannelURL: "https://www.youtube.com/@patchrace", MaxVideos: 10, Quality: "1080p"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	monFalse := false
	qual720 := "720p"
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if _, err := svc.Update(ctx, ch.ID, UpdateInput{Monitored: &monFalse}); err != nil {
			t.Errorf("update monitored: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		if _, err := svc.Update(ctx, ch.ID, UpdateInput{Quality: &qual720}); err != nil {
			t.Errorf("update quality: %v", err)
		}
	}()
	wg.Wait()

	got, err := svc.Get(ctx, ch.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Monitored != false || got.Quality != "720p" {
		t.Fatalf("expected both concurrent updates to persist (monitored=false, quality=720p), got monitored=%v quality=%q", got.Monitored, got.Quality)
	}
}

package creators

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func argValue(args []string, flag string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

func TestArchiveArgsOnlyAskForTheVideosStillMissing(t *testing.T) {
	ch := Channel{ChannelURL: "https://www.youtube.com/@limit", Quality: "1080p", MaxVideos: 25, ArchivedCount: 20}
	args, err := BuildArgs("archive", ch, "/media/Creators/limit")
	if err != nil {
		t.Fatal(err)
	}
	if got := argValue(args, "--max-downloads"); got != "5" {
		t.Errorf("--max-downloads = %q, want 5 (20 of 25 are archived)", got)
	}
	if got := argValue(args, "--playlist-end"); got != "50" {
		t.Errorf("--playlist-end = %q, want the 50 videos a sync lists", got)
	}
	ch.ArchivedCount = 25
	if _, err := BuildArgs("archive", ch, "/media/Creators/limit"); err == nil {
		t.Error("a full channel must not produce a download command")
	}
}

func TestArchiveStopsAtMaxVideos(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	mediaDir := t.TempDir()
	runs := filepath.Join(t.TempDir(), "runs")
	bin := writeStubDownloader(t, "echo run >> '"+runs+"'\n"+
		"for id in AAAAAAAAAAA BBBBBBBBBBB; do f=\"$home/2026-12-01 - Clip [$id].mkv\"; echo v > \"$f\"; echo \"$f\"; done\n"+
		"exit 101\n")
	ch, err := svc.Create(ctx, CreateInput{ChannelURL: "@limitchannel", MaxVideos: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ArchiveChannel(ctx, ch.ID, mediaDir, bin); err != nil {
		t.Fatal(err)
	}
	first, err := svc.Get(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ArchiveChannel(ctx, ch.ID, mediaDir, bin); err != nil {
		t.Fatalf("archiving a full channel: %v", err)
	}
	if raw, _ := os.ReadFile(runs); string(raw) != "run\n" {
		t.Fatalf("downloader started again for a channel that already holds max_videos: %q", raw)
	}
	got, err := svc.Get(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SyncState != "idle" || got.ArchivedCount != 2 {
		t.Errorf("state=%q archived=%d, want idle and 2", got.SyncState, got.ArchivedCount)
	}
	if got.LastArchivedAt == first.LastArchivedAt {
		t.Error("last_archived_at did not move, so the screen keeps waiting for the run")
	}
}

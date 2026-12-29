package creators

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func setMediaDir(t *testing.T, svc *Service, dir string) {
	t.Helper()
	if _, err := svc.db.Main.Exec(
		"INSERT OR REPLACE INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', json_quote(?), '')", dir,
	); err != nil {
		t.Fatal(err)
	}
}

func TestKeptVideosSurviveAnotherChannelWithTheSameFolderName(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	mediaDir := t.TempDir()
	setMediaDir(t, svc, mediaDir)
	bin := writeStubDownloader(t, "f=\"$home/2026-12-01 - Clip [AAAAAAAAAAA].mkv\"; echo v > \"$f\"; echo \"$f\"\n")

	first, err := svc.Create(ctx, CreateInput{ChannelURL: "@samename"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ArchiveChannel(ctx, first.ID, mediaDir, bin); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, first.ID, false, mediaDir); err != nil {
		t.Fatal(err)
	}

	other, err := svc.Create(ctx, CreateInput{ChannelURL: "https://www.youtube.com/c/samename"})
	if err != nil {
		t.Fatal(err)
	}
	if other.FolderSlug == first.FolderSlug {
		t.Errorf("a different channel was given the folder %q that holds kept videos", first.FolderSlug)
	}
	if err := svc.Delete(ctx, other.ID, true, mediaDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, "Creators", first.FolderSlug, "2026-12-01 - Clip [AAAAAAAAAAA].mkv")); err != nil {
		t.Errorf("video kept from the first channel is gone: %v", err)
	}

	again, err := svc.Create(ctx, CreateInput{ChannelURL: "@SameName"})
	if err != nil {
		t.Fatal(err)
	}
	if again.FolderSlug != first.FolderSlug {
		t.Errorf("following the same channel again uses folder %q, want its own folder %q", again.FolderSlug, first.FolderSlug)
	}
}

func TestCreateLeavesFoldersOfUnknownOriginAlone(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	mediaDir := t.TempDir()
	setMediaDir(t, svc, mediaDir)
	for _, dir := range []string{"mystery", "empty/.tmp"} {
		if err := os.MkdirAll(filepath.Join(mediaDir, "Creators", dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(mediaDir, "Creators", "mystery", "old.mkv"), []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	ch, err := svc.Create(ctx, CreateInput{ChannelURL: "@mystery"})
	if err != nil {
		t.Fatal(err)
	}
	if ch.FolderSlug == "mystery" {
		t.Error("a new channel took over a folder that already holds files")
	}
	ch, err = svc.Create(ctx, CreateInput{ChannelURL: "@empty"})
	if err != nil {
		t.Fatal(err)
	}
	if ch.FolderSlug != "empty" {
		t.Errorf("an empty folder should be reused, got %q", ch.FolderSlug)
	}
}

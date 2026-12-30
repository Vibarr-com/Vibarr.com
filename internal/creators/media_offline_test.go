package creators

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUnmountedMediaFolderIsLeftAlone(t *testing.T) {
	ctx := context.Background()
	const now = "2026-12-01T00:00:00Z"
	records := map[string]string{
		"movie":   "INSERT INTO slots (title_id, label, status, file_path, created_at, updated_at) VALUES (?1, 'Main', 'available', 'Movies/A (2020)/A.mkv', ?2, ?2)",
		"channel": "INSERT INTO channel_items (title_id, video_id, name, status, file_path, created_at, updated_at) VALUES (?1, 'AAAAAAAAAAA', 'A', 'archived', 'Creators/other/A.mkv', ?2, ?2)",
	}
	for name, insert := range records {
		t.Run(name, func(t *testing.T) {
			svc := newTestService(t)
			ran := filepath.Join(t.TempDir(), "ran")
			bin := writeStubDownloader(t, "echo run > '"+ran+"'\necho '{\"channel\":\"X\",\"entries\":[]}'\n")
			ch, err := svc.Create(ctx, CreateInput{ChannelURL: "@offline"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.db.Main.Exec(insert, ch.ID, now); err != nil {
				t.Fatal(err)
			}
			empty := t.TempDir()
			missing := filepath.Join(t.TempDir(), "gone")
			for _, dir := range []string{empty, missing} {
				if _, err := svc.SyncChannel(ctx, ch.ID, dir, bin); !errors.Is(err, errMediaOffline) {
					t.Errorf("sync error = %v, want the media folder reported as unmounted", err)
				}
				if _, err := svc.ArchiveChannel(ctx, ch.ID, dir, bin); !errors.Is(err, errMediaOffline) {
					t.Errorf("archive error = %v, want the media folder reported as unmounted", err)
				}
			}
			if entries, err := os.ReadDir(empty); err != nil || len(entries) != 0 {
				t.Errorf("the empty mount point was written to: %v (%v)", entries, err)
			}
			if _, err := os.Stat(missing); !os.IsNotExist(err) {
				t.Errorf("the missing media folder was created (%v)", err)
			}
			if _, err := os.Stat(ran); err == nil {
				t.Error("the downloader ran against an unmounted media folder")
			}
			if got, _ := svc.Get(ctx, ch.ID); got.SyncState != "error" || got.LastError != errMediaOffline.Error() {
				t.Errorf("state=%q error=%q, want the reason shown on the channel", got.SyncState, got.LastError)
			}
		})
	}
}

func TestEmptyMediaFolderOfANewLibraryIsUsed(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bin := writeStubDownloader(t, "echo '{\"channel\":\"X\",\"entries\":[]}'\n")
	ch, err := svc.Create(ctx, CreateInput{ChannelURL: "@fresh"})
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{t.TempDir(), filepath.Join(t.TempDir(), "new")} {
		if _, err := svc.SyncChannel(ctx, ch.ID, dir, bin); err != nil {
			t.Errorf("sync into %s: %v", dir, err)
		}
	}
}

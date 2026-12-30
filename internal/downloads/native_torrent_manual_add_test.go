package downloads_test

import (
	"context"
	"strings"
	"testing"
)

// A torrent the owner adds by hand must show in the queue even when the torrent settings were
// never saved, which is what creates the built-in client otherwise.
func TestHandAddedTorrentShowsInQueueWithoutSavedSettings(t *testing.T) {
	svc, _, _ := builtInTorrentService(t, "torrent")
	ctx := context.Background()
	data, hash := singleFileTorrent(t, "Hand.Added.2024.mkv", []byte(strings.Repeat("hand added torrent ", 4000)))
	if _, err := svc.AddBuiltInTorrent(ctx, "", data, "Hand Added", ""); err != nil {
		t.Fatalf("add: %v", err)
	}
	items, errs := svc.PollLiveQueues(ctx)
	if len(errs) > 0 {
		t.Fatalf("poll errors: %v", errs)
	}
	if _, ok := findQueueItem(items, hash); !ok {
		t.Fatalf("hand-added torrent is missing from the queue: %+v", items)
	}
}

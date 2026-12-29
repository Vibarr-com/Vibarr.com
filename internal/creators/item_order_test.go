package creators

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTrackedVideosAreListedNewestFirst(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	mediaDir := t.TempDir()
	listing := filepath.Join(t.TempDir(), "listing.json")
	bin := writeStubDownloader(t, "case \"$*\" in *--flat-playlist*) cat '"+listing+"'; exit 0;; esac\n"+
		"f=\"$home/2025-03-04 - Old [CCCCCCCCCCC].mkv\"; echo v > \"$f\"; echo \"$f\"\n")
	ch, err := svc.Create(ctx, CreateInput{ChannelURL: "@orderchannel", MaxVideos: 5})
	if err != nil {
		t.Fatal(err)
	}
	sync := func(ids ...string) {
		t.Helper()
		entries := make([]string, len(ids))
		for i, id := range ids {
			entries[i] = `{"id":"` + id + `","title":"v"}`
		}
		if err := os.WriteFile(listing, []byte(`{"entries":[`+strings.Join(entries, ",")+`]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.SyncChannel(ctx, ch.ID, mediaDir, bin); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string, want ...string) []ChannelItem {
		t.Helper()
		items, err := svc.ListItems(ctx, ch.ID, 100)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, it := range items {
			got = append(got, it.VideoID)
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("%s: got %v, want %v", when, got, want)
		}
		return items
	}
	const a, b, c, d, e = "AAAAAAAAAAA", "BBBBBBBBBBB", "CCCCCCCCCCC", "DDDDDDDDDDD", "EEEEEEEEEEE"

	sync(b, c)
	check("first sync", b, c)
	if _, err := svc.ArchiveChannel(ctx, ch.ID, mediaDir, bin); err != nil {
		t.Fatal(err)
	}
	items := check("after archiving the older video", b, c)
	if items[1].UploadDate != "2025-03-04" {
		t.Errorf("archived video has upload date %q, want 2025-03-04", items[1].UploadDate)
	}
	// A new upload arrives and the listing also reaches further back.
	sync(a, b, c, d)
	check("second sync", a, b, c, d)
	// A video that dropped off the listing stays below the listed ones.
	sync(e, a, b, c)
	check("third sync", e, a, b, c, d)
}

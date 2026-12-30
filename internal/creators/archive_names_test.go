package creators

import (
	"context"
	"testing"
)

func TestArchivedVideoWithoutListingGetsReadableName(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bin := writeStubDownloader(t, "for n in '2026-01-02 - Hello_-_big_World [AAAAAAAAAAA].mkv' 'NA - Undated [BBBBBBBBBBB].mkv' '2026-01-02 -  [CCCCCCCCCCC].mkv'; do echo v > \"$home/$n\"; echo \"$home/$n\"; done\n")
	ch, err := svc.Create(ctx, CreateInput{ChannelURL: "@namechannel"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ArchiveChannel(ctx, ch.ID, t.TempDir(), bin); err != nil {
		t.Fatal(err)
	}
	items, err := svc.ListItems(ctx, ch.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"AAAAAAAAAAA": "Hello - big World", "BBBBBBBBBBB": "Undated", "CCCCCCCCCCC": "CCCCCCCCCCC"}
	if len(items) != len(want) {
		t.Fatalf("got %d items, want %d", len(items), len(want))
	}
	for _, it := range items {
		if it.Name != want[it.VideoID] {
			t.Errorf("name of %s = %q, want %q", it.VideoID, it.Name, want[it.VideoID])
		}
	}
}

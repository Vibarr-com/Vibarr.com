package creators

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/player"
)

func TestChannelFolderIsNeverOneThePlayerLeavesOut(t *testing.T) {
	svc := newTestService(t)
	setMediaDir(t, svc, t.TempDir())
	for _, handle := range []string{"@trailers", "@Extras", "@ordinary"} {
		ch, err := svc.Create(context.Background(), CreateInput{ChannelURL: handle})
		if err != nil {
			t.Fatal(err)
		}
		if player.IsSkippedDir(ch.FolderSlug) {
			t.Errorf("%s is saved in %q, a folder the player leaves out", handle, ch.FolderSlug)
		}
		if _, err := JailDir(t.TempDir(), ch.FolderSlug); err != nil {
			t.Errorf("%s: folder %q is refused: %v", handle, ch.FolderSlug, err)
		}
	}
}

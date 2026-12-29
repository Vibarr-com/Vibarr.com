package player_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/player"
)

func TestSafeResolveBlocksTraversalAndShiftsSubtitles(t *testing.T) {
	root := t.TempDir()
	movie := filepath.Join(root, "Dune.mp4")
	sub := filepath.Join(root, "Dune.srt")
	_ = os.WriteFile(movie, []byte("mp4data"), 0o644)
	_ = os.WriteFile(sub, []byte("1\n00:00:01,500 --> 00:00:03,000\nHello Arrakis\n"), 0o644)

	if _, err := player.SafeResolve(root, "../../etc/passwd"); err == nil {
		t.Fatalf("expected traversal rejection")
	}
	if _, err := player.SafeResolve(root, "Dune.mp4"); err != nil {
		t.Fatalf("expected valid path: %v", err)
	}

	files, err := player.ScanLibrary(root, 50)
	if err != nil || len(files) != 1 || len(files[0].Subtitles) != 1 {
		t.Fatalf("unexpected scan: %+v err=%v", files, err)
	}

	vtt := player.RenderVTT("1\n00:00:01,500 --> 00:00:03,000\nHello\n", 500)
	if !strings.Contains(vtt, "00:00:02.000 --> 00:00:03.500") {
		t.Fatalf("expected +500ms shift, got:\n%s", vtt)
	}
}

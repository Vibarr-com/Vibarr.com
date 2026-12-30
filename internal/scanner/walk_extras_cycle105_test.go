package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestWalkPreservesTVSeriesNamedExtrasWhileSkippingMovieExtras(t *testing.T) {
	root := t.TempDir()
	// 1. Real TV series named "Extras" with Season 01 -> MUST be discovered!
	tvEp := filepath.Join(root, "TV", "Extras", "Season 01", "Extras.S01E01.1080p.WEB-DL.mkv")
	if err := os.MkdirAll(filepath.Dir(tvEp), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tvEp, make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Movie Extras folder without Season dir -> MUST still be skipped!
	movExtra := filepath.Join(root, "Movies", "Dune (2021)", "Extras", "Deleted.Scene.mkv")
	if err := os.MkdirAll(filepath.Dir(movExtra), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(movExtra, make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}

	cands, stats, err := Walk(context.Background(), root, WalkOptions{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if len(cands) != 1 || cands[0].RelPath != "TV/Extras/Season 01/Extras.S01E01.1080p.WEB-DL.mkv" {
		t.Fatalf("expected TV/Extras/Season 01 episode discovered and Movie Extras skipped, got cands=%+v stats=%+v", cands, stats)
	}
	if stats.SkippedSample < 1 {
		t.Fatalf("expected movie Extras dir counted in SkippedSample, got %+v", stats)
	}
}

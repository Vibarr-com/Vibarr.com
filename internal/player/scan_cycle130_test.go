package player_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/player"
)

func TestScanLibrarySkipsNASAndSamplesAndFindsSubsSubfolder(t *testing.T) {
	root := t.TempDir()

	// Real movie + Subs/ sidecar
	movieDir := filepath.Join(root, "Movies", "Arrival (2016)")
	subsDir := filepath.Join(movieDir, "Subs")
	if err := os.MkdirAll(subsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(movieDir, "Arrival (2016).mkv"), []byte("video"), 0o644)
	_ = os.WriteFile(filepath.Join(subsDir, "2_English.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nHi\n"), 0o644)

	// Polluting NAS recycle, Synology @eaDir, hidden dir, and Samples/Extras folders
	for _, badDir := range []string{
		filepath.Join(root, "@eaDir", "Arrival (2016).mkv"),
		filepath.Join(root, "#recycle", "Old"),
		filepath.Join(root, ".Trash", "Deleted"),
		filepath.Join(movieDir, "Samples"),
		filepath.Join(movieDir, "Extras"),
	} {
		if err := os.MkdirAll(badDir, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(badDir, "junk.mkv"), []byte("junk"), 0o644)
	}

	files, err := player.ScanLibrary(root, 50)
	if err != nil {
		t.Fatalf("ScanLibrary: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("expected exactly 1 real movie (skipping @eaDir/#recycle/.Trash/Samples/Extras), got %d: %+v", len(files), files)
	}
	if files[0].Name != "Arrival (2016).mkv" {
		t.Fatalf("unexpected file: %+v", files[0])
	}
	if len(files[0].Subtitles) != 1 || files[0].Subtitles[0] != "Movies/Arrival (2016)/Subs/2_English.srt" {
		t.Fatalf("expected Subs/2_English.srt attached to movie, got %+v", files[0].Subtitles)
	}
}

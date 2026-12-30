package player_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/player"
)

func TestScanLibraryAllowedFiltersBeforeApplyingTheLimit(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 30; i++ {
		dir := filepath.Join(root, fmt.Sprintf("A Movie %02d", i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "movie.mkv"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	allowedDir := filepath.Join(root, "Zebra Film")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(allowedDir, "zebra.mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	files, err := player.ScanLibraryAllowed(root, 10, func(rel string) bool { return rel == "Zebra Film/zebra.mkv" })
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].RelPath != "Zebra Film/zebra.mkv" {
		t.Fatalf("the one allowed file must be listed even when %d other files come first, got %+v", 30, files)
	}

	all, err := player.ScanLibrary(root, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 10 {
		t.Fatalf("unfiltered scan should still stop at the limit, got %d", len(all))
	}
}

func TestIsWorkFile(t *testing.T) {
	for name, want := range map[string]bool{
		"Movie.vibarr.tmp.1234.mkv": true,
		"Movie.mkv.vibarr.bak":      true,
		"Movie.mkv":                 false,
		"vibarr.tmp.mkv":            false,
	} {
		if got := player.IsWorkFile(name); got != want {
			t.Errorf("IsWorkFile(%q) = %v, want %v", name, got, want)
		}
	}
}

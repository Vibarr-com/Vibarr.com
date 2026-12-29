package cleanup_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/cleanup"
)

func TestResolveForDeleteRefusesWhenParentFolderIsGone(t *testing.T) {
	mediaDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(mediaDir, "TV"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, missing, reason := cleanup.ResolveForDelete(mediaDir, "Movies/Dune (2021)/Dune.mkv")
	if missing || reason == "" {
		t.Fatalf("missing folder must refuse instead of counting the file as gone, got missing=%v reason=%q", missing, reason)
	}
}

func TestResolveForDeleteCountsRemovedMovieFolderAsGone(t *testing.T) {
	mediaDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(mediaDir, "Movies", "Arrival (2016)"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, missing, reason := cleanup.ResolveForDelete(mediaDir, "Movies/Dune (2021)/Dune.mkv")
	if !missing || reason != "" {
		t.Fatalf("got missing=%v reason=%q, want missing=true", missing, reason)
	}
}

func TestResolveForDeleteRefusesFileInEmptyLibraryFolder(t *testing.T) {
	mediaDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(mediaDir, "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mediaDir, "TV"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, missing, reason := cleanup.ResolveForDelete(mediaDir, "Movies/Dune.mkv")
	if missing || reason == "" {
		t.Fatalf("got missing=%v reason=%q, want a refusal", missing, reason)
	}
}

func TestResolveForDeleteRefusesWhenADeeperShareIsOffline(t *testing.T) {
	mediaDir := t.TempDir()
	for _, d := range []string{"Movies/Arrival (2016)", "Movies/4K"} {
		if err := os.MkdirAll(filepath.Join(mediaDir, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_, _, missing, reason := cleanup.ResolveForDelete(mediaDir, "Movies/4K/Dune (2021)/Dune.mkv")
	if missing || reason == "" {
		t.Fatalf("got missing=%v reason=%q, want a refusal while the 4K folder is empty", missing, reason)
	}
}

func TestResolveForDeleteCountsFileKeptStraightInMediaDirAsGone(t *testing.T) {
	mediaDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(mediaDir, "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, missing, reason := cleanup.ResolveForDelete(mediaDir, "Dune.mkv")
	if !missing || reason != "" {
		t.Fatalf("got missing=%v reason=%q, want missing=true", missing, reason)
	}
}
